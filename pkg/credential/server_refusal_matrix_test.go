package credential //nolint:testpackage // Separate the server's decision from both typed receivers.

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/known/emptypb"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

type refusalGate int

const (
	refusalMissingRole refusalGate = iota
	refusalMissingScope
	refusalRebind
	refusalMetadata
)

type serverRefusalCase struct {
	method  string
	gate    refusalGate
	before  codes.Code
	request proto.Message
}

func TestCredentialServerRefusalMatrix(t *testing.T) {
	material := &pb.TypedMaterial{Version: contract.CredentialWire, TypeId: fixtureType,
		Material: &pb.Material{Fields: testMaterial()}}
	op := toOperation(testOperation())
	source := &pb.SourceRequest{Version: contract.CredentialWire, SourceRef: []byte(canary)}
	cases := []serverRefusalCase{
		{pb.CredentialPlugin_Negotiate_FullMethodName, refusalMetadata, codes.FailedPrecondition,
			&pb.Features{Version: contract.CredentialWire, Features: []string{string(protocol.FeatureMaterial)}}},
		{pb.CredentialPlugin_Declarations_FullMethodName, refusalMetadata, codes.InvalidArgument,
			&pb.Version{Version: contract.CredentialWire + 1}},
		{pb.CredentialPlugin_Discover_FullMethodName, refusalMetadata, codes.NotFound,
			&pb.DiscoveryRequest{Version: contract.CredentialWire, IssuerId: "missing"}},
		{pb.CredentialPlugin_AttachSources_FullMethodName, refusalMissingRole, codes.FailedPrecondition,
			&pb.SourceSet{Version: contract.CredentialWire, ConnectionId: sourceConnection, BindingRevision: 1}},
		{pb.CredentialPlugin_Validate_FullMethodName, refusalMissingRole, codes.FailedPrecondition, material},
		{pb.CredentialPlugin_Describe_FullMethodName, refusalMissingRole, codes.FailedPrecondition, material},
		{pb.CredentialPlugin_Import_FullMethodName, refusalMissingRole, codes.FailedPrecondition,
			&pb.ImportRequest{Version: contract.CredentialWire, TypeId: fixtureType, Document: []byte(canary)}},
		{pb.CredentialPlugin_Issue_FullMethodName, refusalMissingRole, codes.FailedPrecondition,
			&pb.IssueRequest{Version: contract.CredentialWire, IssuerId: fixtureIssuer,
				CandidateKey: "candidate", OperationId: "issue"}},
		{pb.CredentialPlugin_Renew_FullMethodName, refusalMissingRole, codes.FailedPrecondition, op},
		{pb.CredentialPlugin_Revoke_FullMethodName, refusalMissingRole, codes.FailedPrecondition, op},
		{pb.CredentialPlugin_Observe_FullMethodName, refusalMissingRole, codes.FailedPrecondition, op},
		{pb.CredentialBinding_Bind_FullMethodName, refusalRebind, codes.FailedPrecondition, validBind(1)},
		{pb.CredentialHost_Get_FullMethodName, refusalMissingScope, codes.PermissionDenied, source},
		{pb.CredentialHost_Invalidate_FullMethodName, refusalMissingScope, codes.PermissionDenied,
			&pb.Rejection{Version: contract.CredentialWire, SourceRef: source.GetSourceRef(), LeaseHandle: []byte("lease"),
				Revision: 1, Reason: string(TargetRejected)}},
		{pb.CredentialHost_Watch_FullMethodName, refusalMissingScope, codes.PermissionDenied, source},
		{pb.CredentialHost_Prompt_FullMethodName, refusalMissingScope, codes.PermissionDenied,
			promptFrame("no-operation", DeviceCodePrompt{VerificationURI: "https://issuer.example", UserCode: canary})},
	}
	var methods []string
	protoregistry.GlobalFiles.RangeFilesByPackage(cw.Namespace, func(file protoreflect.FileDescriptor) bool {
		for i := range file.Services().Len() {
			s := file.Services().Get(i)
			for j := range s.Methods().Len() {
				methods = append(methods, "/"+string(s.FullName())+"/"+string(s.Methods().Get(j).Name()))
			}
		}
		return true
	})
	require.ElementsMatch(t, methods, convertList(cases, func(c serverRefusalCase) string { return c.method }))
	for _, c := range cases {
		t.Run(strings.TrimPrefix(c.method, "/"+cw.Namespace+"."), c.exercise)
	}
}

type refusalWireResult struct {
	frame           bool
	err             error
	header, trailer metadata.MD
}

type refusalWatchProbe struct{ entries, sends atomic.Int32 }

func (p *refusalWatchProbe) options(method string) []grpc.ServerOption {
	if method != pb.CredentialHost_Watch_FullMethodName {
		return nil
	}
	// gRPC enters stream middleware before the guarded descriptor reads its
	// first message. Count that entry separately from protected sends and
	// native Watch dispatch.
	return []grpc.ServerOption{grpc.StreamInterceptor(func(srv any, stream grpc.ServerStream,
		info *grpc.StreamServerInfo, next grpc.StreamHandler,
	) error {
		if info.FullMethod == method {
			p.entries.Add(1)
			stream = refusalWatchStream{ServerStream: stream, sends: &p.sends}
		}
		return next(srv, stream)
	})}
}

func (p *refusalWatchProbe) check(t *testing.T, method string, entries int32) {
	t.Helper()
	if method == pb.CredentialHost_Watch_FullMethodName {
		require.Equal(t, entries, p.entries.Load(), "each refusal must reach the stream interceptor")
		require.Zero(t, p.sends.Load(), "no protected send may reach the stream interceptor")
	}
}

type refusalWatchStream struct {
	grpc.ServerStream
	sends *atomic.Int32
}

func (s refusalWatchStream) SendMsg(v any) error {
	s.sends.Add(1)
	return s.ServerStream.SendMsg(v)
}

// Use the server-streaming receive primitive even for unary methods. A generated
// unary client can hide a DATA frame preceding a non-OK status. No credential
// client, receipt codec, per-RPC auth or generation cancellation runs here.
func (c serverRefusalCase) raw(ctx context.Context, conn grpc.ClientConnInterface) refusalWireResult {
	ctx, cancel := context.WithTimeout(ctx, testWatchdog)
	defer cancel()
	s, err := conn.NewStream(ctx, &grpc.StreamDesc{ServerStreams: true}, c.method)
	if err != nil {
		return refusalWireResult{err: err}
	}
	if err = s.SendMsg(c.request); err == nil {
		err = s.CloseSend()
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return refusalWireResult{err: err}
	}
	if err = s.RecvMsg(new(emptypb.Empty)); err == nil {
		return refusalWireResult{frame: true}
	}
	h, _ := s.Header() // A trailers-only status has no initial application header.
	return refusalWireResult{err: err, header: h, trailer: s.Trailer()}
}

func (r refusalWireResult) check(t *testing.T, code codes.Code) {
	t.Helper()
	require.False(t, r.frame, "a refusal must not send even an empty response message")
	wantFailure{code: code}.wire(t, r.err, r.trailer)
	for _, md := range []metadata.MD{r.header, r.trailer} {
		for key, values := range md {
			require.True(t, key == "content-type" && slices.Equal(values, []string{"application/grpc"}),
				"class-only refusal carried additional response metadata")
		}
	}
}

type refusalExporter struct {
	method  string
	entered chan sdktrace.ReadOnlySpan
	release chan struct{}
	wait    workerWait
}

func (e refusalExporter) ExportSpans(_ context.Context, spans []sdktrace.ReadOnlySpan) error {
	for _, span := range spans {
		if span.InstrumentationScope().Name == credentialScope && span.SpanKind() == trace.SpanKindServer &&
			span.Name() == strings.TrimPrefix(e.method, "/") {
			select {
			case <-e.release: // Later transport probes must not reopen the barrier.
				return nil
			default:
			}
			e.entered <- span
			return e.wait(e.release, "release server refusal exporter")
		}
	}
	return nil
}

func (refusalExporter) Shutdown(context.Context) error { return nil }

func holdServerRefusal(t *testing.T, method string) (<-chan sdktrace.ReadOnlySpan, func()) {
	t.Helper()
	e := refusalExporter{method, make(chan sdktrace.ReadOnlySpan, 1), make(chan struct{}), workerSignals(t)}
	prev := otel.GetTracerProvider()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(e))
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		otel.SetTracerProvider(prev)
		require.NoError(t, tp.Shutdown(context.Background()))
	})
	return e.entered, sync.OnceFunc(func() { close(e.release) })
}

func (c serverRefusalCase) exercise(t *testing.T) {
	clock := timeutil.NewFakeClock()
	opts, roles := testOpts(clock), testRoles()
	switch c.gate {
	case refusalMissingRole:
		roles = []protocol.Feature{protocol.FeatureMaterial, protocol.FeatureHostCallback}
	case refusalMissingScope:
		opts.Issuers[0].Interaction = []PromptKind{KindDeviceCode}
		roles = append(roles, protocol.FeaturePrompt)
	case refusalRebind, refusalMetadata:
		// Retain the full original agreement for these controls.
	}
	var dispatched atomic.Int32
	countDispatch := func(ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		if info.FullMethod == c.method {
			dispatched.Add(1)
		}
		return next(ctx, in)
	}
	f := configuredBrokerFixture(t, clock, opts, brokerConfig{fixtureConfig: fixtureConfig{interceptor: countDispatch}})
	if c.gate == refusalMissingScope && c.method != pb.CredentialHost_Prompt_FullMethodName {
		(&Plugin{Impl: f.manager}).bindCredentialSources(sourceController(t, func(context.Context) (*nativeConsumer, error) {
			return &nativeConsumer{}, nil
		}, nil))
	}
	ctx, cancel := context.WithTimeout(t.Context(), testWatchdog)
	defer cancel()
	agreed, err := f.client.Negotiate(ctx, roles)
	require.NoError(t, err)
	require.ElementsMatch(t, roles, agreed)
	_, err = f.client.Declarations(ctx, fixtureOwner)
	require.NoError(t, err)

	host := telemetryHost{contexts: make(chan context.Context, 4)}
	var conn grpc.ClientConnInterface = f.conn
	var g *bindGeneration
	var watch refusalWatchProbe
	if c.gate == refusalMissingScope {
		// This existing broker fixture omits only ServeCredentials' automatic
		// server shutdown on gen.retire. The proven callback socket stays up.
		serveCallbackWithInterceptor(t, f, host, countDispatch, watch.options(c.method)...)
		conn, g = f.manager.callbackClient().conn, f.client.currentBind()
		if c.method == pb.CredentialHost_Prompt_FullMethodName {
			require.Nil(t, f.client.scopes.forPrompt("no-operation", KindDeviceCode))
		} else {
			withdrawRefusalSource(ctx, t, f)
		}
	} else {
		stop, bindErr := f.client.ServeCredentials(ctx, rejectCallbacks{})
		require.NoError(t, bindErr)
		t.Cleanup(stop)
		g = f.manager.callbackClient().generation
	}
	f.client.mu.RLock()
	pin := f.client.binding.channels.primary
	if c.gate == refusalMissingScope {
		pin = f.client.binding.channels.callback
	}
	f.client.mu.RUnlock()
	require.NoError(t, g.check())
	dispatched.Store(0) // Bind setup is not the rebind attempt under test.

	// A valid changed offer on the proven primary self-retires. Use an
	// independently dialed mTLS connection only for its non-retiring control.
	control := conn
	selfRetires := c.method == pb.CredentialPlugin_Negotiate_FullMethodName
	if selfRetires {
		control = dialFixtureAddress(t, f.address, f.hostTLS)
	}
	c.raw(t.Context(), control).check(t, c.before)
	require.NoError(t, g.check(), "live refusal control must not retire the pair")
	require.Empty(t, host.contexts, "live scope refusal reached native callback")
	watch.check(t, c.method, 1)

	entered, release := holdServerRefusal(t, c.method)
	defer release()
	done := make(chan refusalWireResult, 1)
	go func() { done <- c.raw(t.Context(), conn) }()
	span := awaitValue(t, entered, "early refusal entering the server exporter")
	require.Contains(t, span.Attributes(), attribute.Int(codeAttribute, int(c.before)))
	if c.gate != refusalMetadata {
		require.Zero(t, dispatched.Load(), "refusal must precede unary middleware dispatch")
	}
	require.Empty(t, host.contexts, "scope refusal must not open a native subscription or callback")
	if !selfRetires {
		require.NoError(t, g.check(), "the early error was exported with a live bind")
		g.retire()
	}
	awaitSignal(t, g.lifetime.Done(), "the tested endpoint's bind retired")
	release()
	code := codes.Unauthenticated
	if c.gate == refusalMetadata {
		code = c.before
	}
	awaitValue(t, done, "raw terminal status after export").check(t, code)
	watch.check(t, c.method, 2)
	require.Empty(t, host.contexts, "neither refusal dispatched native callbacks")
	c.checkSocket(t, conn, pin, roles)
}

func withdrawRefusalSource(ctx context.Context, t *testing.T, f *brokerFixture) {
	t.Helper()
	ref := []byte(canary)
	require.NoError(t, f.client.AttachSources(ctx, sourceConnection, 1, []SourceRef{{Slot: "registry", Ref: ref}}))
	prior := f.client.scopes.lookup(ref, true)
	require.NotNil(t, prior, "the actual consumer reference must first be installed")
	require.NoError(t, f.client.AttachSources(ctx, sourceConnection, 2, nil))
	awaitSignal(t, prior.life.Done(), "withdrawal of the installed source")
	require.Nil(t, f.client.scopes.lookup(ref, true))
}

// Complete another RPC on the same TLS exporter, not just a Ready ClientConn.
// Each metadata method must still return useful data without any protected grant.
func (c serverRefusalCase) checkSocket(
	t *testing.T, conn grpc.ClientConnInterface, pin tlsChannel, roles []protocol.Feature,
) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), testWatchdog)
	defer cancel()
	var remote peer.Peer
	p := pb.NewCredentialPluginClient(conn)
	switch {
	case c.gate == refusalMissingScope:
		var trailer metadata.MD
		req := &pb.SourceRequest{Version: contract.CredentialWire, SourceRef: []byte(canary)}
		r, err := pb.NewCredentialHostClient(conn).Get(ctx, req, grpc.Peer(&remote), grpc.Trailer(&trailer))
		require.Nil(t, r)
		wantFailure{code: codes.Unauthenticated}.wire(t, err, trailer)
	case c.method == pb.CredentialPlugin_Negotiate_FullMethodName:
		r, err := p.Negotiate(ctx,
			&pb.Features{Version: contract.CredentialWire, Features: offered(roles)}, grpc.Peer(&remote))
		require.NoError(t, err)
		require.ElementsMatch(t, offered(roles), r.GetFeatures())
	case c.method == pb.CredentialPlugin_Discover_FullMethodName:
		req := &pb.DiscoveryRequest{Version: contract.CredentialWire, IssuerId: fixtureIssuer}
		r, err := p.Discover(ctx, req, grpc.Peer(&remote))
		require.NoError(t, err)
		require.Len(t, r.GetCandidates(), 1)
		require.Equal(t, "candidate", r.GetCandidates()[0].GetIssuerKey())
	default:
		r, err := p.Declarations(ctx, versionFrame(), grpc.Peer(&remote))
		require.NoError(t, err)
		require.NotEmpty(t, r.GetTypes())
	}
	id, ok := authenticatedChannel(remote.AuthInfo)
	require.True(t, ok && pin.matches(id), "the original raw serving socket must remain connected")
}
