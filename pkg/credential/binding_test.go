package credential //nolint:testpackage // Verify both sides of the exact-channel binding.

import (
	"context"
	"crypto/tls"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/tap"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

func validBind(id uint32) *pb.BindRequest {
	return &pb.BindRequest{Version: contract.CredentialWire, BrokerId: id, ChannelAuthenticated: proto.Bool(true)}
}

func requireBindRefusal(t *testing.T, p *PluginClient, service HostService, code codes.Code) {
	t.Helper()
	stop, err := p.ServeCredentials(t.Context(), service)
	require.Nil(t, stop)
	require.Equal(t, code, status.Code(err))
	require.Empty(t, status.Convert(err).Message())
}

func TestBindRequiresOfferOwnerBrokerAndStrictTrue(t *testing.T) {
	clock := timeutil.NewFakeClock()
	f := newBrokerFixture(t, clock, testOpts(clock))
	ctx := t.Context()
	wire := pb.NewCredentialBindingClient(f.conn)
	_, err := wire.Bind(ctx, validBind(1))
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	requireBindRefusal(t, f.client, rejectCallbacks{}, codes.FailedPrecondition)
	_, err = f.client.Negotiate(ctx, testRoles())
	require.NoError(t, err)
	requireBindRefusal(t, f.client, rejectCallbacks{}, codes.FailedPrecondition)
	_, err = f.client.Declarations(ctx, "wrong-owner")
	require.Error(t, err)
	requireBindRefusal(t, f.client, rejectCallbacks{}, codes.FailedPrecondition)
	_, err = f.client.Declarations(ctx, fixtureOwner)
	require.NoError(t, err)
	requireBindRefusal(t, f.client, nil, codes.FailedPrecondition)
	var absent *rejectCallbacks
	requireBindRefusal(t, f.client, absent, codes.FailedPrecondition)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	stop, err := f.client.ServeCredentials(canceled, rejectCallbacks{})
	require.Nil(t, stop)
	require.ErrorIs(t, err, context.Canceled)

	for _, req := range []*pb.BindRequest{
		{Version: contract.CredentialWire, BrokerId: 1},
		{Version: contract.CredentialWire, BrokerId: 1, ChannelAuthenticated: proto.Bool(false)},
		{Version: contract.CredentialWire + 1, BrokerId: 1, ChannelAuthenticated: proto.Bool(true)},
		validBind(0),
	} {
		_, err = wire.Bind(ctx, req)
		require.Equal(t, codes.InvalidArgument, status.Code(err))
		require.Empty(t, status.Convert(err).Message())
	}
	require.Nil(t, f.manager.callbackClient())
	stop, err = f.client.ServeCredentials(ctx, rejectCallbacks{})
	require.NoError(t, err)
	t.Cleanup(stop)
	require.NotNil(t, f.manager.callbackClient())
	_, err = wire.Bind(ctx, &pb.BindRequest{}) // Rebind refusal precedes even decoding the invalid request.
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	requireBindRefusal(t, f.client, rejectCallbacks{}, codes.FailedPrecondition)

	withoutBroker := newFixture(t, clock, testOpts(clock), fixtureConfig{})
	handshake(t, withoutBroker.client)
	requireBindRefusal(t, withoutBroker.client, rejectCallbacks{}, codes.FailedPrecondition)
	_, err = pb.NewCredentialBindingClient(withoutBroker.conn).Bind(ctx, validBind(1))
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	missingRole := newBrokerFixture(t, clock, testOpts(clock))
	_, err = missingRole.client.Negotiate(ctx, []protocol.Feature{protocol.FeatureMaterial, protocol.FeatureTypes})
	require.NoError(t, err)
	_, err = missingRole.client.Declarations(ctx, fixtureOwner)
	require.NoError(t, err)
	requireBindRefusal(t, missingRole.client, rejectCallbacks{}, codes.FailedPrecondition)
	_, err = pb.NewCredentialBindingClient(missingRole.conn).Bind(ctx, validBind(1))
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
}

func TestBothBoundChannelsRejectSecondConnectionWithSameCertificate(t *testing.T) {
	clock := timeutil.NewFakeClock()
	var validates atomic.Int32
	countValidations := func(ctx context.Context, info *tap.Info) (context.Context, error) {
		if info.FullMethodName == pb.CredentialPlugin_Validate_FullMethodName {
			validates.Add(1)
		}
		return ctx, nil
	}
	f := configuredBrokerFixture(t, clock, testOpts(clock), brokerConfig{tap: countValidations})
	handshake(t, f.client)
	ctx, cancel := context.WithCancel(t.Context())
	stop, err := f.client.ServeCredentials(ctx, rejectCallbacks{})
	cancel() // Only binding, not subsequent calls, used this lifetime.
	require.NoError(t, err)
	t.Cleanup(stop)
	require.NoError(t, f.client.Validate(t.Context(), fixtureType, testMaterial()))
	callback := f.manager.callbackClient()
	require.NotNil(t, callback)

	primary2 := dialFixtureAddress(t, f.address, f.hostTLS)
	_, err = pb.NewCredentialPluginClient(primary2).Declarations(t.Context(), versionFrame())
	require.NoError(t, err, "negotiated metadata is process-scoped")
	for _, path := range []string{pb.CredentialPlugin_Validate_FullMethodName, pb.CredentialPlugin_Import_FullMethodName,
		pb.CredentialPlugin_AttachSources_FullMethodName, pb.CredentialPlugin_Issue_FullMethodName} {
		err = primary2.Invoke(t.Context(), path, &pb.Version{}, &pb.Version{})
		require.Equal(t, codes.Unauthenticated, status.Code(err), path)
	}
	before := validates.Load()
	// Simulate gRPC selecting the replacement transport locally. Its matching
	// certificate and working metadata endpoint cannot receive even headers.
	v := pb.NewCredentialPluginClient(&credentialConn{ClientConnInterface: primary2, client: f.client})
	_, err = v.Validate(t.Context(), &pb.TypedMaterial{Version: contract.CredentialWire, TypeId: fixtureType,
		Material: &pb.Material{Fields: testMaterial()}})
	require.Equal(t, codes.Unauthenticated, status.Code(err))
	require.Equal(t, before, validates.Load())

	var remote peer.Peer
	_, err = pb.NewCredentialHostClient(callback.conn).Get(t.Context(), &pb.SourceRequest{}, grpc.Peer(&remote))
	require.Equal(t, codes.InvalidArgument, status.Code(err), "original callback reached the decoder")
	require.NotNil(t, remote.Addr)
	broker2 := dialFixtureAddress(t, remote.Addr, f.pluginTLS)
	for _, path := range []string{
		pb.CredentialHost_Get_FullMethodName,
		pb.CredentialHost_Invalidate_FullMethodName,
		pb.CredentialHost_Prompt_FullMethodName,
	} {
		err = broker2.Invoke(t.Context(), path, &pb.Version{}, &pb.Version{})
		require.Equal(t, codes.Unauthenticated, status.Code(err), path)
	}
	watch, err := pb.NewCredentialHostClient(broker2).Watch(t.Context(), &pb.SourceRequest{})
	require.NoError(t, err)
	_, err = recvBoundWatch(t, watch, "Watch refused on second connection")
	require.Equal(t, codes.Unauthenticated, status.Code(err))

	// Even an identical host certificate at a new endpoint cannot receive
	// callback call headers. A public RPC on that socket is the control.
	var checks atomic.Int32
	s := grpc.NewServer(grpc.Creds(credentials.NewTLS(f.hostTLS)), grpc.InTapHandle(
		func(ctx context.Context, _ *tap.Info) (context.Context, error) {
			checks.Add(1)
			return ctx, nil
		}))
	healthpb.RegisterHealthServer(s, health.NewServer())
	control := healthpb.NewHealthClient(connectFixture(t, s, credentials.NewTLS(f.pluginTLS), nil))
	_, err = control.Check(t.Context(), &healthpb.HealthCheckRequest{})
	require.NoError(t, err)
	_, err = control.Check(t.Context(), &healthpb.HealthCheckRequest{}, grpc.PerRPCCredentials(callback.auth))
	require.Equal(t, codes.Unauthenticated, status.Code(err))
	require.Equal(t, int32(1), checks.Load())

	stop()
	stop()
	require.Equal(t, codes.Unauthenticated, status.Code(f.client.Validate(t.Context(), fixtureType, testMaterial())))
	waitCallbackClosed(t, callback)
	require.Nil(t, f.manager.callbackClient())
	_, err = f.wire.Validate(t.Context(), &pb.TypedMaterial{})
	require.Equal(t, codes.Unauthenticated, status.Code(err))
	requireBindRefusal(t, f.client, rejectCallbacks{}, codes.FailedPrecondition)
}

func waitCallbackClosed(t *testing.T, client *hostClient) {
	t.Helper()
	conn, ok := client.conn.(*grpc.ClientConn)
	require.True(t, ok, "expected broker gRPC connection, got %T", client.conn)
	ctx, cancel := context.WithTimeout(t.Context(), testWatchdog)
	defer cancel()
	for state := conn.GetState(); state != connectivity.Shutdown; state = conn.GetState() {
		require.True(t, conn.WaitForStateChange(ctx, state), "deadlock waiting for broker shutdown")
	}
}

func TestBindIndependentlyVerifiesBothTLSRolesAndPeerLeaves(t *testing.T) {
	clock := timeutil.NewFakeClock()
	for _, tc := range []struct {
		name        string
		change      func(*tls.Config, *tls.Config)
		bindsOnWire int32
	}{
		{"host-did-not-verify-plugin-on-primary", func(h, _ *tls.Config) {
			h.InsecureSkipVerify = true
		}, 0},
		{"host-sent-no-client-certificate", func(_, p *tls.Config) { p.ClientAuth = tls.NoClientCert }, 0},
		{"plugin-did-not-verify-host-on-primary", func(_, p *tls.Config) { p.ClientAuth = tls.RequireAnyClientCert }, 1},
		{"plugin-did-not-verify-host-on-broker", func(_, p *tls.Config) {
			p.InsecureSkipVerify = true
		}, 1},
		{"host-did-not-verify-plugin-on-broker", func(h, _ *tls.Config) { h.ClientAuth = tls.RequireAnyClientCert }, 1},
		{"different-verified-plugin-leaf", func(h, p *tls.Config) {
			other := testTLSConfig(t, clock).Certificates[0]
			h.ClientCAs.AddCert(other.Leaf)
			p.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return &other, nil }
		}, 1},
		{"different-verified-host-leaf", func(h, p *tls.Config) {
			other := testTLSConfig(t, clock).Certificates[0]
			p.RootCAs.AddCert(other.Leaf)
			h.GetCertificate = func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return &other, nil }
		}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var received atomic.Int32
			f := configuredBrokerFixture(t, clock, testOpts(clock), brokerConfig{changeTLS: tc.change,
				tap: func(ctx context.Context, h *tap.Info) (context.Context, error) {
					if h.FullMethodName == pb.CredentialBinding_Bind_FullMethodName {
						received.Add(1)
					}
					return ctx, nil
				}})
			handshake(t, f.client)
			requireBindRefusal(t, f.client, rejectCallbacks{}, codes.Unauthenticated)
			require.Equal(t, tc.bindsOnWire, received.Load())
			require.Nil(t, f.manager.callbackClient())
			_, err := f.wire.Validate(t.Context(), &pb.TypedMaterial{})
			require.Equal(t, codes.Unauthenticated, status.Code(err))
			requireBindRefusal(t, f.client, rejectCallbacks{}, codes.FailedPrecondition)
			if tc.name == "plugin-did-not-verify-host-on-primary" {
				_, err = pb.NewCredentialBindingClient(f.conn).Bind(t.Context(), &pb.BindRequest{})
				require.Equal(t, codes.Unauthenticated, status.Code(err), "verify the primary before decoding Bind")
			}
		})
	}
}

func TestBindSpansAndProcessRetirement(t *testing.T) {
	clock := timeutil.NewFakeClock()
	for _, refuse := range []bool{false, true} {
		name := "success"
		if refuse {
			name = "refusal"
		}
		t.Run(name, func(t *testing.T) {
			obs := installRPCRecorder(t)
			cfg := brokerConfig{fixtureConfig: fixtureConfig{logger: obs.log}}
			if refuse {
				cfg.interceptor = func(
					ctx context.Context, in any, method *grpc.UnaryServerInfo, next grpc.UnaryHandler,
				) (any, error) {
					if method.FullMethod == pb.CredentialBinding_Bind_FullMethodName {
						return nil, status.Error(codes.PermissionDenied, canary)
					}
					return next(ctx, in)
				}
			}
			f := configuredBrokerFixture(t, clock, testOpts(clock), cfg)
			handshake(t, f.client)
			stop, err := f.client.ServeCredentials(ambientContext(t.Context()), rejectCallbacks{})
			code := codes.OK
			if refuse {
				code = codes.PermissionDenied
				require.Nil(t, stop)
				require.Equal(t, code, status.Code(err))
				require.EqualError(t, err, code.String())
			} else {
				require.NoError(t, err)
				t.Cleanup(stop)
			}
			assertCredentialTelemetry(t, obs, strings.TrimPrefix(pb.CredentialBinding_Bind_FullMethodName, "/"),
				[]trace.SpanKind{trace.SpanKindServer, trace.SpanKindClient}, code, "")
			f.retire()
			awaitSignal(t, f.client.binding.done, "process binding retired")
			require.Nil(t, f.manager.callbackClient())
			requireBindRefusal(t, f.client, rejectCallbacks{}, codes.FailedPrecondition)
		})
	}
}

type echoProbe struct {
	healthpb.UnimplementedHealthServer
	reflected chan<- error
}

func (p echoProbe) Check(ctx context.Context, _ *healthpb.HealthCheckRequest) (*healthpb.HealthCheckResponse, error) {
	// A server holding the right certificate can reflect the plugin's proof,
	// but cannot construct the host acknowledgement from broker TLS alone.
	values := metadata.ValueFromIncomingContext(ctx, proofHeader)
	if len(values) == 1 {
		err := grpc.SetTrailer(ctx, metadata.Pairs(proofHeader, values[0]))
		p.reflected <- err
		if err != nil {
			return nil, err
		}
	}
	return &healthpb.HealthCheckResponse{Status: healthpb.HealthCheckResponse_SERVING}, nil
}

func TestCorrectCertificateAndReflectedProbeCannotBind(t *testing.T) {
	clock := timeutil.NewFakeClock()
	f := newBrokerFixture(t, clock, testOpts(clock))
	handshake(t, f.client)
	id := f.client.broker.NextId()
	ready, done := make(chan *grpc.Server, 1), make(chan struct{})
	reflected := make(chan error, 1)
	go func() {
		defer close(done)
		f.client.broker.AcceptAndServe(id, func(options []grpc.ServerOption) *grpc.Server {
			s := grpc.NewServer(options...)
			healthpb.RegisterHealthServer(s, echoProbe{reflected: reflected})
			ready <- s
			return s
		})
	}()
	s := awaitValue(t, ready, "private probe served")
	t.Cleanup(func() {
		s.Stop()
		awaitSignal(t, done, "private probe shutdown")
	})
	_, err := pb.NewCredentialBindingClient(f.conn).Bind(t.Context(), validBind(id))
	require.NoError(t, awaitValue(t, reflected, "private probe staged the reflected proof trailer"))
	require.Equal(t, codes.Unauthenticated, status.Code(err))
	require.Nil(t, f.manager.callbackClient())
	_, err = f.wire.Validate(t.Context(), &pb.TypedMaterial{})
	require.Equal(t, codes.Unauthenticated, status.Code(err))
}

func TestPrivateProbeDoesNotNormalizeAmbiguousHealthFrames(t *testing.T) {
	request, err := proto.Marshal(&healthpb.HealthCheckRequest{})
	require.NoError(t, err)
	require.NoError(t, admitProbeRequest(request))
	require.Error(t, admitProbeRequest([]byte{0x0a, 0x00}))
	reply, err := proto.Marshal(&healthpb.HealthCheckResponse{Status: healthpb.HealthCheckResponse_SERVING})
	require.NoError(t, err)
	require.NoError(t, admitProbeReply(reply))
	require.Error(t, admitProbeReply(append([]byte{0x08, 0x00}, reply...)))
	require.Error(t, admitProbeReply(nil))
}
