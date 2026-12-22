package credential //nolint:testpackage // Only an in-package test can satisfy the private authenticated-bind gate.

import (
	"context"
	"crypto/tls"
	"net"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/tap"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/internal/instanceclock"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/internal/testbroker"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

const (
	fixtureOwner  = "registry"
	fixtureType   = "registry.robot/v1"
	fixtureIssuer = "login"
	canary        = "P2-private-marker-N9fzL0JrAJbP"
	// handleCanary is the revocation handle of the test issuer's leases. It is never the renewal state
	// (canary), nor part of it or of the material: a test which reads what Revoke received can tell them apart.
	handleCanary = "P2-revocation-handle-Qk3vT7XwEzs1"
)

func testRoles() []protocol.Feature {
	return []protocol.Feature{
		protocol.FeatureMaterial, protocol.FeatureTypes, protocol.FeatureIssuers, protocol.FeatureSlots,
		protocol.FeatureHostCallback,
	}
}
func testMaterial() Material { return Material{"token": []byte(canary)} }
func testIssue() IssueRequest {
	return IssueRequest{IssuerID: fixtureIssuer, CandidateKey: "candidate", OperationID: "attempt", Silent: true,
		Target: []Claim{{Kind: "host", Value: "registry.example.test"}}, MaxTTL: time.Hour}
}
func testOperation() LeaseOperation {
	return LeaseOperation{IssuerID: fixtureIssuer, OperationID: "attempt", LeaseHandle: []byte("lease"),
		Revision: 1, IssuerPrivateState: []byte(canary), Silent: true, MaxTTL: time.Hour}
}

// testRevocation is the test lease as a host names it to Revoke and Observe: by the revocation handle once
// the peers agreed on credential.revocation-handle.v1, and by the issuer's private state before that.
func testRevocation(agreed []protocol.Feature) LeaseOperation {
	op := testOperation()
	if slices.Contains(agreed, protocol.FeatureRevocationHandle) {
		op.IssuerPrivateState, op.RevocationHandle = nil, []byte(handleCanary)
	}
	return op
}

// handled gives a lease of the test issuer the revocation handle it returns once the host negotiated one.
func handled(lease IssuedLease) IssuedLease {
	lease.RevocationHandle = []byte(handleCanary)
	return lease
}

func testOpts(clock timeutil.Clock) PluginOpts {
	meta := Metadata{Type: fixtureType, IdentityLabel: "robot", PrivilegeTier: &PrivilegeTier{Scale: "tier", Ordinal: 0},
		TargetClaims: []Claim{{Kind: "host", Value: "registry.example.test"}}}
	issued := func() IssuedLease {
		r := Issued(testMaterial(), Until(clock.Now().Add(time.Minute)))
		r.IssuerPrivateState, r.Renewable, r.RenewAfter = []byte(canary), true, clock.Now().Add(time.Second)
		r.RevocationHandle = []byte(handleCanary)
		return r
	}
	observe := func(context.Context, LeaseOperation) (Observation, error) {
		return Observation{Outcome: ObservationRevoked, ObservedAt: clock.Now()}, nil
	}
	return PluginOpts{Types: []Type{{ID: fixtureType, Extends: TypeBearer,
		Validate: func(_ context.Context, m Material) error {
			if string(m["token"]) != canary {
				return ErrInvalidMaterial
			}
			return nil
		},
		Describe: func(context.Context, Material) (Metadata, error) { return meta, nil },
		Import: func(_ context.Context, in ImportRequest) (ImportResult, error) {
			return ImportResult{
				Credentials: []CredentialDraft{{Key: "draft", Metadata: meta, Material: Bearer(in.Document)}},
				Connections: []ConnectionDraft{{Plugin: "images", Label: "robot registry",
					Slots: map[string]string{"registry": "draft"}}},
			}, nil
		}}},
		Issuers: []Issuer{{ID: fixtureIssuer, Produces: fixtureType, Revocation: Verified,
			Discover: func(context.Context) ([]Candidate, error) {
				return []Candidate{{Key: "candidate", Metadata: meta}}, nil
			},
			Issue: func(_ context.Context, in IssueRequest) (IssueResult, error) {
				if in.OperationID == "pending" {
					return Pending{Handle: []byte(canary), RetryAfter: time.Second}, nil
				}
				return issued(), nil
			},
			Renew: func(_ context.Context, in LeaseOperation) (IssueResult, error) {
				if string(in.IssuerPrivateState) != canary {
					return nil, ErrInvalidMaterial
				}
				return issued(), nil
			}, Revoke: observe, Observe: observe}}, Slots: []Slot{{Name: "registry", Accepts: []string{TypeBearer}}}}
}

// A fresh authenticated endpoint uses an isolated trust root and deterministic
// certificate time. A real gRPC handshake, not synthetic peer metadata, drives the gate.
func testTLS(t *testing.T, clock timeutil.Clock) credentials.TransportCredentials {
	t.Helper()
	return credentials.NewTLS(testTLSConfig(t, clock))
}

func testTLSConfig(t *testing.T, clock timeutil.Clock) *tls.Config {
	t.Helper()
	return testbroker.Identity(t, fixtureOwner, clock)
}

type wireFixture struct {
	client *PluginClient
	conn   *grpc.ClientConn
	wire   pb.CredentialPluginClient
}

type fixtureConfig struct {
	bound, plaintext bool
	logger           logging.Logger
	interceptor      grpc.UnaryServerInterceptor
	foreign          pb.CredentialPluginServer
}

// Register this peer using only the generated service descriptor: production
// SDK guards must not preempt a test of the host's independent rejection.
func uncheckedPeer(t *testing.T, clock timeutil.Clock, opts PluginOpts) *pluginServer {
	t.Helper()
	m, err := NewManager(fixtureOwner, opts)
	require.NoError(t, err)
	return &pluginServer{manager: m, clock: clock}
}

func TestDeclarationsReturnDetachedMessages(t *testing.T) {
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	opts.Types[0].Fields = []Field{{Name: "scope"}}
	opts.Issuers[0].Requires = []Slot{{Name: "cloud", Accepts: []string{TypeOpaque}}}
	s := uncheckedPeer(t, clock, opts)
	want := proto.CloneOf(s.manager.inventory)
	first, err := s.Declarations(t.Context(), versionFrame())
	require.NoError(t, err)
	first.GetSlots()[0].Accepts[0] = TypeBasic
	first.GetIssuers()[0].Produces = TypeBasic
	first.GetIssuers()[0].GetRequires()[0].Accepts[0] = TypeBasic
	first.GetTypes()[0].GetFields()[0].Name = "changed"
	*first.GetTypes()[0].Extends = TypeBasic
	second, err := s.Declarations(t.Context(), versionFrame())
	require.NoError(t, err)
	require.True(t, proto.Equal(want, second))
	require.True(t, proto.Equal(want, s.manager.inventory))
}

func newFixture(t *testing.T, clock timeutil.Clock, opts PluginOpts, cfg fixtureConfig) wireFixture {
	t.Helper()
	if cfg.bound {
		f := configuredBrokerFixture(t, clock, opts, brokerConfig{fixtureConfig: cfg})
		handshake(t, f.client)
		stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
		require.NoError(t, err)
		t.Cleanup(stop)
		return f.wireFixture
	}
	m, err := NewManager(fixtureOwner, opts)
	require.NoError(t, err)
	transport := insecure.NewCredentials()
	if !cfg.plaintext {
		transport = testTLS(t, clock)
	}
	options := []grpc.ServerOption{grpc.Creds(transport)}
	if cfg.interceptor != nil {
		options = append(options, grpc.ChainUnaryInterceptor(cfg.interceptor))
	}
	log := cfg.logger
	if log == nil {
		log = logging.NewNop()
	}
	var server *grpc.Server
	if cfg.foreign == nil {
		server = sdk.GRPCServerFactoryWithLogger(log, options)
	} else {
		server = grpc.NewServer(options...) // The hostile peer does not run SDK middleware.
	}
	p := &Plugin{Impl: m}
	instanceclock.Set(p, clock)
	if cfg.foreign != nil {
		pb.RegisterCredentialPluginServer(server, cfg.foreign)
	} else {
		require.NoError(t, p.GRPCServer(nil, server))
	}
	conn := connectFixture(t, server, transport, sdk.GRPCDialOptionsWithLogger(log))
	v, err := p.GRPCClient(t.Context(), nil, conn)
	require.NoError(t, err)
	client, ok := v.(*PluginClient)
	require.True(t, ok)
	return wireFixture{client: client, conn: conn, wire: pb.NewCredentialPluginClient(conn)}
}

func connectFixture(t *testing.T, server *grpc.Server, transport credentials.TransportCredentials,
	opts []grpc.DialOption,
) *grpc.ClientConn {
	t.Helper()
	listener := bufconn.Listen(cw.MaxFrameBytes)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = server.Serve(listener)
	}()
	t.Cleanup(func() {
		server.Stop()
		_ = listener.Close()
		awaitSignal(t, done, "in-memory gRPC server exit")
	})
	opts = append(opts, grpc.WithTransportCredentials(transport),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }))
	conn, err := grpc.NewClient("passthrough:///registry", opts...)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func handshake(t *testing.T, client *PluginClient) Inventory {
	t.Helper()
	agreed, err := client.Negotiate(t.Context(), testRoles())
	require.NoError(t, err)
	require.ElementsMatch(t, testRoles(), agreed)
	inventory, err := client.Declarations(t.Context(), fixtureOwner)
	require.NoError(t, err)
	return inventory
}

func TestCredentialRPCRoundTrip(t *testing.T) {
	clock := timeutil.NewFakeClock()
	fixture := newFixture(t, clock, testOpts(clock), fixtureConfig{bound: true})
	p, ctx := fixture.client, t.Context()
	require.Len(t, handshake(t, p).Types, 1)
	require.NoError(t, p.Validate(ctx, fixtureType, testMaterial()))
	meta, err := p.Describe(ctx, fixtureType, testMaterial())
	require.NoError(t, err)
	require.Equal(t, fixtureType, meta.Type)
	require.NotNil(t, meta.PrivilegeTier)
	drafts, err := p.Import(ctx, ImportRequest{Type: fixtureType, Document: []byte(canary)})
	require.NoError(t, err)
	require.Equal(t, testMaterial(), drafts.Credentials[0].Material)
	require.Equal(t, "draft", drafts.Connections[0].Slots["registry"])
	candidates, err := p.Discover(ctx, fixtureIssuer)
	require.NoError(t, err)
	require.Equal(t, []Candidate{{Key: "candidate", Metadata: meta}}, candidates)
	request := testIssue()
	issued, err := p.Issue(ctx, request)
	require.NoError(t, err)
	v, ok := issued.(IssuedLease)
	require.True(t, ok)
	require.Equal(t, []byte(canary), v.IssuerPrivateState)
	require.Equal(t, testMaterial(), v.Material)
	expires, finite := v.Expiry.ExpiresAt()
	require.True(t, finite)
	require.Equal(t, clock.Now().Add(time.Minute), expires)
	request.OperationID = "pending"
	next, err := p.Issue(ctx, request)
	require.NoError(t, err)
	require.Equal(t, Pending{Handle: []byte(canary), RetryAfter: time.Second}, next)
	renewed, err := p.Renew(ctx, testOperation())
	require.NoError(t, err)
	require.Equal(t, issued, renewed)
	for _, fn := range []func(context.Context, LeaseOperation) (Observation, error){p.Revoke, p.Observe} {
		observation, opErr := fn(ctx, testOperation())
		require.NoError(t, opErr)
		require.Equal(t, Observation{Outcome: ObservationRevoked, ObservedAt: clock.Now()}, observation)
	}
	_, err = fixture.wire.AttachSources(ctx, &pb.SourceSet{
		Version: contract.CredentialWire, ConnectionId: "conn", BindingRevision: 1,
	})
	require.Equal(t, codes.FailedPrecondition, status.Code(err), "no resource controller owns this connection")
}

func TestMetadataAndPredecodeGate(t *testing.T) {
	clock := timeutil.NewFakeClock()
	fixture := newFixture(t, clock, testOpts(clock), fixtureConfig{})
	ctx := t.Context()
	const path = "/omniview.sdk.credential.v1.CredentialPlugin/"
	methods := []string{"Validate", "Describe", "Import", "Issue", "Renew", "Revoke", "Observe", "AttachSources"}
	for _, method := range append([]string{"Declarations", "Discover"}, methods...) {
		err := fixture.conn.Invoke(ctx, path+method, &pb.Version{}, &pb.Version{})
		require.Equal(t, codes.FailedPrecondition, status.Code(err), method)
	}
	handshake(t, fixture.client)
	candidates, err := fixture.client.Discover(ctx, fixtureIssuer)
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	for _, method := range methods {
		// Empty bodies fail admission (control below). The earlier gate must
		// win, even though this production connection really uses mTLS.
		err = fixture.conn.Invoke(ctx, path+method, &pb.Version{}, &pb.Version{})
		require.Equal(t, codes.Unauthenticated, status.Code(err), method)
		require.Empty(t, status.Convert(err).Message())
	}
	err = fixture.conn.Invoke(ctx, path+"Discover", &pb.Version{}, &pb.Version{})
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	_, err = fixture.client.Issue(ctx, testIssue())
	require.Equal(t, codes.Unauthenticated, status.Code(err))
}

func TestGuardedChecksBindBeforeDecode(t *testing.T) {
	clock := timeutil.NewFakeClock()
	server := uncheckedPeer(t, clock, testOpts(clock))
	require.NoError(t, server.agreement.install(testRoles()))
	codec := encoding.GetCodecV2("proto")
	data, err := codec.Marshal(versionFrame())
	require.NoError(t, err)
	defer data.Free()

	for _, method := range pb.CredentialPlugin_ServiceDesc.Methods {
		switch method.MethodName {
		case "Negotiate", "Discover":
			continue // Declarations is the admitted metadata control.
		}
		t.Run(method.MethodName, func(t *testing.T) {
			calls := 0
			_, callErr := server.guarded(method)(server, t.Context(), func(out any) error {
				calls++
				return codec.Unmarshal(data, out)
			}, nil)
			if method.MethodName == "Declarations" {
				require.NoError(t, callErr)
				require.Equal(t, 1, calls)
				return
			}
			require.Equal(t, codes.Unauthenticated, status.Code(callErr))
			require.Zero(t, calls)
		})
	}
}

func TestPositiveBindDoesNotSubstituteForMTLS(t *testing.T) {
	clock := timeutil.NewFakeClock()
	bound := newBrokerFixture(t, clock, testOpts(clock))
	handshake(t, bound.client)
	stop, err := bound.client.ServeCredentials(t.Context(), rejectCallbacks{})
	require.NoError(t, err)
	t.Cleanup(stop)
	// Same live manager and negotiated role, but a different, plaintext socket.
	server := grpc.NewServer()
	require.NoError(t, (&Plugin{Impl: bound.manager}).GRPCServer(nil, server))
	plain := connectFixture(t, server, insecure.NewCredentials(), nil)
	wire := pb.NewCredentialPluginClient(plain)
	_, err = wire.Negotiate(t.Context(), &pb.Features{Version: contract.CredentialWire, Features: offered(testRoles())})
	require.NoError(t, err)
	_, err = wire.Validate(t.Context(), &pb.TypedMaterial{
		Version: contract.CredentialWire, TypeId: fixtureType, Material: &pb.Material{Fields: testMaterial()},
	})
	require.Equal(t, codes.Unauthenticated, status.Code(err))
}

func TestTypedClientRefusesPlaintextBeforeSendingValidate(t *testing.T) {
	clock := timeutil.NewFakeClock()
	ctx := t.Context()
	var received atomic.Int32
	// Count stream headers, not handler dispatches. Even a request rejected by the decoder counts.
	server := grpc.NewServer(grpc.InTapHandle(func(ctx context.Context, info *tap.Info) (context.Context, error) {
		if info.FullMethodName == pb.CredentialPlugin_Validate_FullMethodName {
			received.Add(1)
		}
		return ctx, nil
	}))
	pb.RegisterCredentialPluginServer(server, uncheckedPeer(t, clock, testOpts(clock)))
	conn := connectFixture(t, server, insecure.NewCredentials(), nil)
	client := newFixture(t, clock, testOpts(clock), fixtureConfig{bound: true}).client
	client.rpc = pb.NewCredentialPluginClient(&credentialConn{ClientConnInterface: conn, client: client})
	_, err := pb.NewCredentialPluginClient(conn).Validate(ctx, &pb.TypedMaterial{
		Version: contract.CredentialWire, TypeId: fixtureType, Material: &pb.Material{Fields: testMaterial()},
	})
	require.NoError(t, err)
	require.Equal(t, int32(1), received.Load())
	err = client.Validate(ctx, fixtureType, testMaterial())
	require.Equal(t, codes.Unauthenticated, status.Code(err))
	require.Equal(t, int32(1), received.Load())
}
