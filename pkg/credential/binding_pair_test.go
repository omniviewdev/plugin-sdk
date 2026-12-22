package credential //nolint:testpackage // Exercise both original sockets with a peer that does not fence requests.

import (
	"context"
	"crypto/tls"
	"net"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/hashicorp/go-plugin"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	grpcpeer "google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/tap"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// Only the proof exchange is shared. This peer keeps its callback socket
// and accepts Validate without consulting the SDK's plugin binding at all.
type independentPairPeer struct {
	*pluginServer
	callback chan *grpc.ClientConn
	own      func(*grpc.ClientConn)
	sockets  dialObserver
	reply    <-chan struct{}
}

func (p *independentPairPeer) fixtureBinding(b *plugin.GRPCBroker) pb.CredentialBindingServer {
	return &independentBinder{broker: b, peer: p}
}

func (*independentPairPeer) Validate(context.Context, *pb.TypedMaterial) (*pb.Version, error) {
	return versionFrame(), nil
}

type independentBinder struct {
	pb.UnimplementedCredentialBindingServer
	broker *plugin.GRPCBroker
	peer   *independentPairPeer
}

func (b *independentBinder) Bind(ctx context.Context, req *pb.BindRequest) (*pb.Version, error) {
	primary, ok := incomingChannel(ctx)
	if !ok || !req.GetChannelAuthenticated() {
		return nil, classError(codes.Unauthenticated)
	}
	conn, err := b.broker.DialWithOptions(req.GetBrokerId(), grpc.WithIdleTimeout(0),
		grpc.WithStatsHandler(&b.peer.sockets))
	if err != nil {
		return nil, classError(codes.Unavailable)
	}
	b.peer.own(conn)
	if _, err = proveCallback(ctx, primary, conn); err != nil {
		_ = conn.Close()
		return nil, err
	}
	// The proof RPC can finish before the ClientConn publishes Ready. As the real plugin does, wait
	// for that before going on: the tests take this connection to have been Ready once they have it.
	b.peer.sockets.awaitReady(ctx, conn)
	b.peer.callback <- conn
	if b.peer.reply != nil {
		select {
		case <-b.peer.reply:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return versionFrame(), nil
}

func independentPairFixture(
	t *testing.T, reply <-chan struct{}, cfg brokerConfig,
) (*brokerFixture, *independentPairPeer) {
	t.Helper()
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	peer := &independentPairPeer{pluginServer: uncheckedPeer(t, clock, opts),
		callback: make(chan *grpc.ClientConn, 1), reply: reply,
		own: func(conn *grpc.ClientConn) { t.Cleanup(func() { _ = conn.Close() }) }}
	cfg.foreign = peer
	f := configuredBrokerFixture(t, clock, opts, cfg)
	handshake(t, f.client)
	return f, peer
}

// Hold the replacement TLS handshake until the old picker is visibly gone.
// This makes both transitions observable even if reconnect is very fast.
type reconnectGate struct {
	first   chan net.Conn
	release chan struct{}
}

func newReconnectGate() *reconnectGate {
	return &reconnectGate{first: make(chan net.Conn, 1), release: make(chan struct{})}
}

func (g *reconnectGate) install(config *tls.Config) {
	var handshakes atomic.Uint32
	config.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		if handshakes.Add(1) == 1 {
			g.first <- hello.Conn
		} else {
			select {
			case <-g.release:
			case <-hello.Context().Done():
				return nil, hello.Context().Err()
			}
		}
		return nil, nil //nolint:nilnil // Keep the real verified server configuration.
	}
}

func (g *reconnectGate) awaitReady(t *testing.T, conn *grpc.ClientConn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), testWatchdog)
	defer cancel()
	require.True(t, conn.WaitForStateChange(ctx, connectivity.Ready), "original picker did not leave Ready")
	conn.Connect()
	close(g.release)
	for state := conn.GetState(); state != connectivity.Ready; state = conn.GetState() {
		require.NotEqual(t, connectivity.Shutdown, state)
		require.True(t, conn.WaitForStateChange(ctx, state), "replacement transport not ready")
	}
}

func TestPrimaryShutdownFencesRawGetOnOriginalCallback(t *testing.T) {
	sealedCallbackAfterPrimaryLoss(t, false)
}

func TestPrimaryReconnectCannotRestoreRawGetOnOriginalCallback(t *testing.T) {
	sealedCallbackAfterPrimaryLoss(t, true)
}

func sealedCallbackAfterPrimaryLoss(t *testing.T, reconnect bool) {
	t.Helper()
	gate := newReconnectGate()
	f, peer := independentPairFixture(t, nil, brokerConfig{changeTLS: func(_, server *tls.Config) {
		gate.install(server)
	}})
	var gets atomic.Int32
	host := &callbackTestHost{get: func(context.Context, []byte) (Lease, error) {
		gets.Add(1)
		return callbackTestLease(), nil
	}}
	stop, err := f.client.ServeCredentials(t.Context(), host)
	require.NoError(t, err)
	t.Cleanup(stop)
	conn := awaitValue(t, peer.callback, "independent peer's proven callback")
	raw := pb.NewCredentialHostClient(conn) // No SDK auth or terminal wrapper on this sender.
	req := &pb.SourceRequest{Version: contract.CredentialWire, SourceRef: []byte("bound-" + canary)}
	setCallbackTestRefs(t, &f.client.scopes, 1, []SourceRef{{Slot: "registry", Ref: req.GetSourceRef()}},
		f.manager.inventory.GetSlots())
	lease, err := raw.Get(t.Context(), req)
	require.NoError(t, err)
	require.NotNil(t, lease)
	require.Equal(t, int32(1), gets.Load())
	// Hold only the teardown callback. The original end signal and the
	// receiver's TLS/generation checks remain live; a closed server cannot
	// accidentally satisfy this refusal.
	require.True(t, f.client.binding.unfollow())
	callbackSocket := f.client.binding.callback

	if reconnect {
		f.client.mu.RLock()
		pin := f.client.binding.channels.primary
		f.client.mu.RUnlock()
		require.NoError(t, awaitValue(t, gate.first, "original primary socket").Close())
		awaitSignal(t, f.client.observer.original().Done(), "original primary transport end")
		gate.awaitReady(t, f.conn)
		ctx, cancel := context.WithTimeout(t.Context(), testWatchdog)
		defer cancel()
		var remote grpcpeer.Peer
		_, err = f.wire.Declarations(ctx, versionFrame(), grpc.Peer(&remote))
		require.NoError(t, err)
		replacement, ok := authenticatedChannel(remote.AuthInfo)
		require.True(t, ok)
		require.False(t, pin.matches(replacement))
		require.Equal(t, connectivity.Ready, f.conn.GetState())
	} else {
		require.NoError(t, f.conn.Close())
		require.Equal(t, connectivity.Shutdown, f.conn.GetState())
	}
	awaitSignal(t, f.client.binding.gen.lifetime.Done(), "original pair retired with server still running")
	var remote grpcpeer.Peer
	lease, err = raw.Get(t.Context(), req, grpc.Peer(&remote))
	require.Equal(t, codes.Unauthenticated, status.Code(err))
	require.Empty(t, status.Convert(err).Message())
	channel, verified := authenticatedChannel(remote.AuthInfo)
	require.True(t, verified)
	require.True(t, f.client.binding.channels.callback.matches(channel))
	require.NoError(t, callbackSocket.Err())
	require.Nil(t, lease)
	require.Equal(t, int32(1), gets.Load(), "host must withhold admission, not just hide the returned lease")
	stop()
	awaitSignal(t, f.client.binding.done, "retirement from primary loss")
}

func TestCallbackLossFencesValidateBeforeIndependentPeerReceivesHeaders(t *testing.T) {
	var received atomic.Int32
	countValidate := func(ctx context.Context, info *tap.Info) (context.Context, error) {
		if info.FullMethodName == pb.CredentialPlugin_Validate_FullMethodName {
			received.Add(1)
		}
		return ctx, nil
	}
	f, peer := independentPairFixture(t, nil, brokerConfig{tap: countValidate})
	stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
	require.NoError(t, err)
	t.Cleanup(stop)
	conn := awaitValue(t, peer.callback, "independent peer's proven callback")
	require.NoError(t, f.client.Validate(t.Context(), fixtureType, testMaterial()))
	require.Equal(t, int32(1), received.Load())
	// Wait for the transport's own end, not the SDK's retirement goroutine.
	// A sender with only a live flag could still send over the working primary.
	f.client.mu.RLock()
	socket := f.client.binding.callback
	f.client.mu.RUnlock()
	require.NotNil(t, socket)
	require.NoError(t, conn.Close())
	awaitSignal(t, socket.Done(), "original callback transport ended at host")
	err = f.client.Validate(t.Context(), fixtureType, testMaterial())
	require.Equal(t, codes.Unauthenticated, status.Code(err))
	require.Empty(t, status.Convert(err).Message())
	require.Equal(t, int32(1), received.Load(), "not even headers may reach the peer")
	_, err = f.wire.Validate(t.Context(), &pb.TypedMaterial{Version: contract.CredentialWire, TypeId: fixtureType,
		Material: &pb.Material{Fields: testMaterial()}})
	require.NoError(t, err, "independent peer still accepts Validate on this same primary socket")
	require.Equal(t, int32(2), received.Load())
}

func TestCallbackReconnectBetweenProofAndBindReplyCannotPublish(t *testing.T) {
	reply := make(chan struct{})
	resume := sync.OnceFunc(func() { close(reply) })
	defer resume()
	gate := newReconnectGate()
	f, peer := independentPairFixture(t, reply, brokerConfig{changeTLS: func(host, _ *tls.Config) {
		gate.install(host)
	}})
	type outcome struct {
		stop func()
		err  error
	}
	result := make(chan outcome, 1)
	go func() {
		stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
		result <- outcome{stop, err}
	}()
	conn := awaitValue(t, peer.callback, "both exporters proven before Bind reply")
	f.client.mu.RLock()
	socket, pin := f.client.binding.callback, f.client.binding.channels.callback
	f.client.mu.RUnlock()
	require.NotNil(t, socket)
	local := peer.sockets.original()
	require.NotNil(t, local)
	require.Equal(t, connectivity.Ready, conn.GetState())
	require.NoError(t, awaitValue(t, gate.first, "original broker socket").Close())
	awaitSignal(t, socket.Done(), "original callback ended before publication")
	awaitSignal(t, local.Done(), "plugin observed original callback end")
	// Force a real reconnect before allowing Bind to return. Even the same
	// ready ClientConn and certificates must not restore the old proof.
	gate.awaitReady(t, conn)
	ctx, cancel := context.WithTimeout(t.Context(), testWatchdog)
	defer cancel()
	var remote grpcpeer.Peer
	_, err := pb.NewCredentialHostClient(conn).Get(ctx, &pb.SourceRequest{}, grpc.Peer(&remote))
	require.Equal(t, codes.Unauthenticated, status.Code(err))
	replacement, ok := authenticatedChannel(remote.AuthInfo)
	require.True(t, ok)
	require.False(t, pin.matches(replacement))
	require.Equal(t, connectivity.Ready, conn.GetState())
	resume()
	got := awaitValue(t, result, "Bind refused after original socket end")
	require.Nil(t, got.stop)
	require.Equal(t, codes.Unauthenticated, status.Code(got.err))
	require.Empty(t, status.Convert(got.err).Message())
	require.Nil(t, f.client.currentBind())
	requireBindRefusal(t, f.client, rejectCallbacks{}, codes.FailedPrecondition)
}

// Hold a successfully received Bind result on the host, before publication.
// A Ready replacement and a still-live, independently owned callback cannot
// take the place of the original outgoing primary that proved this pair.
func TestOutgoingPrimaryReconnectBetweenReceiptAndPublication(t *testing.T) {
	gate := newReconnectGate()
	f, peer := independentPairFixture(t, nil, brokerConfig{changeTLS: func(_, server *tls.Config) {
		gate.install(server)
	}})
	held, release := holdCredentialReceipt(t, pb.CredentialBinding_Bind_FullMethodName)
	defer release()
	type outcome struct {
		stop func()
		err  error
	}
	result := make(chan outcome, 1)
	go func() {
		stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
		result <- outcome{stop, err}
	}()
	callback := awaitValue(t, peer.callback, "independent peer completed both channel proofs")
	awaitSignal(t, held, "successful Bind receipt before local publication")
	f.client.mu.RLock()
	pin, incoming := f.client.binding.channels.primary, f.client.binding.callback
	f.client.mu.RUnlock()
	require.NotNil(t, incoming)
	// The held receipt is ahead of the host's own wait for the primary to publish Ready.
	f.client.observer.awaitReady(t.Context(), f.conn)
	require.Equal(t, connectivity.Ready, f.conn.GetState())
	require.NoError(t, awaitValue(t, gate.first, "original outgoing primary").Close())
	awaitSignal(t, f.client.observer.original().Done(), "host observed original outgoing TLS socket end")
	gate.awaitReady(t, f.conn)
	ctx, cancel := context.WithTimeout(t.Context(), testWatchdog)
	defer cancel()
	var remote grpcpeer.Peer
	_, err := f.wire.Declarations(ctx, versionFrame(), grpc.Peer(&remote))
	require.NoError(t, err)
	replacement, verified := authenticatedChannel(remote.AuthInfo)
	require.True(t, verified)
	require.False(t, pin.matches(replacement))
	require.Equal(t, connectivity.Ready, f.conn.GetState())
	require.Equal(t, connectivity.Ready, callback.GetState())
	require.NoError(t, incoming.Err(), "the original, independently owned callback is still live")
	release()
	got := awaitValue(t, result, "original outgoing connection required for publication")
	require.Nil(t, got.stop)
	wantFailure{code: codes.Unauthenticated}.host(t, got.err)
	require.Nil(t, f.client.currentBind())
	requireBindRefusal(t, f.client, rejectCallbacks{}, codes.FailedPrecondition)
}

func TestRefusedAgreementRetiresIndependentPeerBeforeClientTelemetry(t *testing.T) {
	f, _ := independentPairFixture(t, nil, brokerConfig{})
	stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
	require.NoError(t, err)
	defer stop()
	require.NotNil(t, f.client.currentBind())
	held, release := holdCredentialReceipt(t, pb.CredentialPlugin_Negotiate_FullMethodName)
	defer release()
	refused := make(chan error, 1)
	go func() {
		_, negErr := f.client.Negotiate(t.Context(), []protocol.Feature{protocol.FeatureMaterial})
		refused <- negErr
	}()
	awaitSignal(t, held, "client observer for refused agreement")
	// The peer's independent binder never retires the host on its behalf.
	require.Nil(t, f.client.currentBind())
	awaitSignal(t, f.client.binding.done, "original host binding stopped before telemetry")
	release()
	require.Equal(t, codes.FailedPrecondition, status.Code(awaitValue(t, refused, "refusal delivered")))
}

// This host does not run ServeCredentials: the primary's disappearance cannot
// ask this callback server to shut down or reject a request for the plugin.
type independentCallbackProbe struct {
	healthpb.UnimplementedHealthServer
	primary atomic.Pointer[tlsChannel]
}

type independentCallbackHost struct {
	pb.UnimplementedCredentialHostServer
	gets atomic.Int32
}

func (h *independentCallbackProbe) Check(
	ctx context.Context, _ *healthpb.HealthCheckRequest,
) (*healthpb.HealthCheckResponse, error) {
	primary := h.primary.Load()
	callback, ok := incomingChannel(ctx)
	if !ok || primary == nil || !primary.leaf.Equal(callback.leaf) {
		return nil, classError(codes.Unauthenticated)
	}
	pair := channelPair{primary: *primary, callback: callback}
	if !pair.verifies(pluginProof, metadata.ValueFromIncomingContext(ctx, proofHeader)) {
		return nil, classError(codes.Unauthenticated)
	}
	if err := grpc.SetTrailer(ctx, metadata.Pairs(proofHeader, string(pair.proof(hostProof)))); err != nil {
		return nil, err
	}
	return &healthpb.HealthCheckResponse{Status: healthpb.HealthCheckResponse_SERVING}, nil
}

func (h *independentCallbackHost) Get(context.Context, *pb.SourceRequest) (*pb.LeaseReply, error) {
	h.gets.Add(1)
	return leaseFrame(callbackTestLease()), nil
}

func TestPrimaryLossFencesPluginSenderBeforeIndependentHostReceivesGet(t *testing.T) {
	clock := timeutil.NewFakeClock()
	f := newBrokerFixture(t, clock, testOpts(clock))
	handshake(t, f.client)
	h := &independentCallbackHost{}
	probe := &independentCallbackProbe{}
	id := f.client.broker.NextId()
	listener, err := f.client.broker.Accept(id)
	require.NoError(t, err)
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(f.hostTLS)))
	healthpb.RegisterHealthServer(server, probe)
	pb.RegisterCredentialHostServer(server, h)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = server.Serve(listener)
	}()
	t.Cleanup(func() {
		server.Stop()
		awaitSignal(t, done, "independent host shutdown")
	})
	auth := channelCheck(func(primary tlsChannel) (map[string]string, error) {
		probe.primary.Store(&primary)
		return nil, nil //nolint:nilnil // Pin the actual primary without sending extra metadata.
	})
	_, err = pb.NewCredentialBindingClient(f.conn).Bind(t.Context(), validBind(id), grpc.PerRPCCredentials(auth))
	require.NoError(t, err)
	client := f.manager.callbackClient()
	require.NotNil(t, client)
	g := client.generation
	g.mu.Lock()
	original := g.incoming
	g.mu.Unlock()
	require.NotNil(t, original)

	req := &pb.SourceRequest{Version: contract.CredentialWire, SourceRef: []byte("bound-" + canary)}
	raw := pb.NewCredentialHostClient(client.conn)
	var peer grpcpeer.Peer
	lease, err := raw.Get(t.Context(), req, grpc.PerRPCCredentials(client.auth), grpc.Peer(&peer))
	require.NoError(t, err)
	require.NotNil(t, lease)
	require.Equal(t, int32(1), h.gets.Load())
	// Own the socket's physical Close in this fixture, without altering
	// the original transport signals or the per-RPC credential.
	bind := &f.manager.binding
	bind.mu.Lock()
	conn := bind.conn
	bind.conn = nil
	bind.mu.Unlock()
	t.Cleanup(func() { _ = conn.Close() })

	require.NoError(t, f.conn.Close())
	awaitSignal(t, original.Done(), "original primary ended at plugin")
	lease, err = raw.Get(t.Context(), req, grpc.PerRPCCredentials(client.auth))
	require.Equal(t, codes.Unauthenticated, status.Code(err))
	require.Nil(t, lease)
	require.Equal(t, int32(1), h.gets.Load(), "plugin must not disclose the source ref")
	var same grpcpeer.Peer
	_, err = raw.Get(t.Context(), req, grpc.Peer(&same))
	require.NoError(t, err, "independent host still accepts Get on this exact callback")
	first, ok := authenticatedChannel(peer.AuthInfo)
	require.True(t, ok)
	last, ok := authenticatedChannel(same.AuthInfo)
	require.True(t, ok)
	require.True(t, first.matches(last))
	require.Equal(t, int32(2), h.gets.Load())
}

func TestBindRequiresDialObserverFromSamePluginInstance(t *testing.T) {
	for _, tc := range []struct {
		name string
		dial func(*Plugin) []grpc.DialOption
	}{
		{"absent", func(*Plugin) []grpc.DialOption { return nil }},
		{"wrong-instance", func(*Plugin) []grpc.DialOption { return []grpc.DialOption{(&Plugin{}).GRPCDialOption()} }},
		{"duplicate", func(p *Plugin) []grpc.DialOption {
			return []grpc.DialOption{p.GRPCDialOption(), p.GRPCDialOption()}
		}},
		{"mixed-observers", func(p *Plugin) []grpc.DialOption {
			return []grpc.DialOption{(&Plugin{}).GRPCDialOption(), p.GRPCDialOption()}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var binds, validates atomic.Int32
			clock := timeutil.NewFakeClock()
			f := configuredBrokerFixture(t, clock, testOpts(clock), brokerConfig{dialOptions: tc.dial,
				tap: func(ctx context.Context, info *tap.Info) (context.Context, error) {
					switch info.FullMethodName {
					case pb.CredentialBinding_Bind_FullMethodName:
						binds.Add(1)
					case pb.CredentialPlugin_Validate_FullMethodName:
						validates.Add(1)
					}
					return ctx, nil
				}})
			handshake(t, f.client) // Metadata-only negotiation and owner pin still work.
			requireBindRefusal(t, f.client, rejectCallbacks{}, codes.Unauthenticated)
			err := f.client.Validate(t.Context(), fixtureType, testMaterial())
			require.Equal(t, codes.Unauthenticated, status.Code(err))
			require.Empty(t, status.Convert(err).Message())
			require.Zero(t, binds.Load(), "no unauthenticated offer should leave the host")
			require.Zero(t, validates.Load())
			require.Nil(t, f.manager.callbackClient())
		})
	}
}

func TestReusedDialObserverIrrevocablyRetiresFirstProcess(t *testing.T) {
	clock := timeutil.NewFakeClock()
	cfg := brokerConfig{hostPlugin: &Plugin{}}
	first := configuredBrokerFixture(t, clock, testOpts(clock), cfg)
	handshake(t, first.client)
	stop, err := first.client.ServeCredentials(t.Context(), rejectCallbacks{})
	require.NoError(t, err)
	t.Cleanup(stop)
	require.NoError(t, first.client.Validate(t.Context(), fixtureType, testMaterial()))
	gen := first.client.currentBind()
	require.NotNil(t, gen)

	second := configuredBrokerFixture(t, clock, testOpts(clock), cfg)
	handshake(t, second.client)
	requireBindRefusal(t, second.client, rejectCallbacks{}, codes.Unauthenticated)
	_, err = first.wire.Declarations(t.Context(), versionFrame())
	require.NoError(t, err, "first primary still serves metadata on its original socket")
	require.Equal(t, codes.Unauthenticated, status.Code(first.client.Validate(t.Context(), fixtureType, testMaterial())))
	awaitSignal(t, gen.lifetime.Done(), "first generation retired after observer reuse")
	require.Nil(t, first.client.currentBind())
}
