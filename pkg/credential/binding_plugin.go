package credential

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/internal/credentialwire/channel"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	rp "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// The caller may impose a shorter budget. Neither this deadline nor its
// cancellation is the lifetime of a successfully bound callback channel.
const bindTimeout = 5 * time.Second

type pluginBinding struct {
	mu        sync.RWMutex
	attempted bool
	closed    bool
	cancel    context.CancelFunc
	gen       *bindGeneration
	channels  *channelPair
	conn      *grpc.ClientConn
	client    *hostClient
}

func (b *pluginBinding) liveLocked() bool {
	return b.client != nil && b.gen.check() == nil
}

func (b *pluginBinding) primaryGeneration(ctx context.Context) *bindGeneration {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if !b.liveLocked() {
		return nil
	}
	id, ok := incomingChannel(ctx)
	if !ok || !b.channels.primary.matches(id) {
		return nil
	}
	return b.gen
}

func (b *pluginBinding) checkCallback(id tlsChannel) (map[string]string, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if !b.liveLocked() || !b.channels.callback.matches(id) {
		return nil, classError(codes.Unauthenticated)
	}
	return nil, nil //nolint:nilnil // Authentication only; no application headers.
}

func (m *Manager) callbackClient() *hostClient {
	b := &m.binding
	b.mu.RLock()
	defer b.mu.RUnlock()
	if !b.liveLocked() {
		return nil
	}
	return b.client
}

// Close permanently retires the plugin's credential binding. SDK Serve calls
// it at process shutdown; a closed or uncertain binding is never replaced.
func (p *Plugin) Close() error {
	if p.Impl == nil {
		return nil
	}
	return p.Impl.binding.close()
}

func (b *pluginBinding) close() error {
	b.mu.Lock()
	if b.gen != nil {
		b.gen.retire()
	}
	b.closed = true
	conn, cancel := b.conn, b.cancel
	b.channels, b.conn, b.client, b.cancel = nil, nil, nil, nil
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if conn != nil {
		return ProviderError(conn.Close())
	}
	return nil
}

type bindingServer struct {
	pb.UnimplementedCredentialBindingServer
	plugin *pluginServer
	broker *plugin.GRPCBroker
}

func registerBinding(reg grpc.ServiceRegistrar, pluginServer *pluginServer, broker *plugin.GRPCBroker) {
	s := &bindingServer{plugin: pluginServer, broker: broker}
	desc := pb.CredentialBinding_ServiceDesc
	desc.Methods = []grpc.MethodDesc{{MethodName: "Bind", Handler: s.bind}}
	reg.RegisterService(&desc, s)
}

// Middleware can return a nominal Version without ever invoking native Bind.
// Only the generation accepted by this invocation can authorize success.
func bindResult(accepted *atomic.Pointer[bindGeneration], result error) error {
	if g := accepted.Load(); g != nil {
		return g.result(result, nil)
	}
	if result == nil {
		return classError(codes.FailedPrecondition)
	}
	return result
}

// Capture the peer from the original gRPC context before decoding. Neither a
// supplied flag, an interceptor's context nor a later RPC can provide this pin.
//
//nolint:revive // grpc.MethodHandler requires the service argument before the context.
func (s *bindingServer) bind(
	_ any, ctx context.Context, dec func(any) error, outer grpc.UnaryServerInterceptor,
) (out any, err error) { //nolint:nonamedreturns // Recovery and tracing sanitize the final result.
	clean, span := startServerTrace(ctx, pb.CredentialBinding_Bind_FullMethodName)
	b := &s.plugin.manager.binding
	var accepted atomic.Pointer[bindGeneration] // Middleware may dispatch on another goroutine.
	defer func() {
		if recover() != nil {
			out, err = nil, classError(codes.Internal)
		}
		out, err = deliverMetadataReply("Bind", out, ProviderError(err), span, func(result error) error {
			return bindResult(&accepted, result)
		})
	}()
	primary, authenticated := incomingChannel(ctx)
	if !authenticated {
		return nil, classError(codes.Unauthenticated)
	}
	if s.broker == nil || !s.plugin.agreement.has(protocol.FeatureHostCallback) ||
		!s.plugin.agreement.has(protocol.FeatureMaterial) {
		return nil, classError(codes.FailedPrecondition)
	}
	socket := channel.ConnectionLifetime(ctx)
	if socket == nil || socket.Err() != nil {
		return nil, classError(codes.Unauthenticated)
	}
	b.mu.RLock()
	used := b.closed || b.attempted
	if used && b.client != nil && b.channels.primary.matches(primary) && b.liveLocked() {
		accepted.Store(b.gen) // A live rebind refusal is still tied to this original socket.
	}
	b.mu.RUnlock()
	if used {
		return nil, classError(codes.FailedPrecondition)
	}
	var req pb.BindRequest
	if err = credentialDecoder(dec)(&req); err != nil {
		return nil, err
	}
	h := func(call context.Context, in any) (any, error) {
		r, ok := in.(*pb.BindRequest)
		if !ok || r.GetVersion() != contract.CredentialWire || r.GetBrokerId() == 0 || !r.GetChannelAuthenticated() {
			return nil, classError(codes.InvalidArgument)
		}
		g, connectErr := s.connect(linkedLifetime(call), socket, primary, r.GetBrokerId())
		if connectErr != nil {
			return nil, connectErr
		}
		accepted.Store(g)
		return versionFrame(), nil
	}
	if outer == nil {
		return h(clean, &req)
	}
	return outer(clean, &req, &grpc.UnaryServerInfo{Server: s, FullMethod: pb.CredentialBinding_Bind_FullMethodName}, h)
}

func (s *bindingServer) connect(
	ctx, socket context.Context, primary tlsChannel, id uint32,
) (*bindGeneration, error) {
	ctx, cancel := context.WithTimeout(ctx, bindTimeout)
	defer cancel()
	m := s.plugin.manager
	b := &m.binding
	b.mu.Lock()
	if b.closed || b.attempted {
		b.mu.Unlock()
		return nil, classError(codes.FailedPrecondition)
	}
	gen := newBindGeneration(context.Background())
	b.attempted, b.cancel, b.gen = true, cancel, gen
	b.mu.Unlock()

	observer := &dialObserver{}
	conn, err := dialCallback(ctx, s.broker, id, observer)
	if err != nil {
		_ = b.close()
		return nil, err
	}
	channels, err := proveCallback(ctx, primary, conn)
	if err != nil {
		_ = conn.Close()
		_ = b.close()
		return nil, err
	}
	// The proof RPC can finish before ClientConn publishes Ready to observe.
	observer.awaitReady(ctx, conn)
	b.mu.Lock()
	if b.closed || ctx.Err() != nil || !gen.observe(socket, observer.original(), conn) {
		cause := ctx.Err()
		b.mu.Unlock()
		_ = b.close()
		_ = conn.Close()
		if cause != nil {
			return nil, ProviderError(cause)
		}
		return nil, classError(codes.Unavailable)
	}
	b.channels, b.conn, b.cancel = channels, conn, nil
	b.client = newHostClient(conn, m, s.plugin.clock, channelCheck(b.checkCallback), gen)
	b.client.agreed = s.plugin.agreement.snapshot()
	context.AfterFunc(gen.lifetime, func() { _ = b.close() })
	b.mu.Unlock()
	return gen, nil
}

func dialCallback(
	ctx context.Context, broker *plugin.GRPCBroker, id uint32, observer *dialObserver,
) (*grpc.ClientConn, error) {
	// go-plugin's Dial has its own bounded wait for broker routing, but no
	// context parameter. A canceled bind must not install or leak a late dial.
	type result struct {
		conn *grpc.ClientConn
		err  error
	}
	ch := make(chan result)
	go func() {
		// An idle consumer still owns this exact socket. A discretionary
		// gRPC idle reconnect would retire an otherwise healthy binding.
		conn, err := broker.DialWithOptions(id, grpc.WithIdleTimeout(0), grpc.WithStatsHandler(observer))
		select {
		case ch <- result{conn, err}:
		case <-ctx.Done():
			if conn != nil {
				_ = conn.Close()
			}
		}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			return nil, classError(codes.Unavailable)
		}
		return r.conn, nil
	case <-ctx.Done():
		return nil, ProviderError(ctx.Err())
	}
}

func proveCallback(ctx context.Context, primary tlsChannel, conn *grpc.ClientConn) (*channelPair, error) {
	var mu sync.Mutex
	pair := channelPair{primary: primary}
	auth := channelCheck(func(id tlsChannel) (map[string]string, error) {
		mu.Lock()
		defer mu.Unlock()
		if !id.leaf.Equal(primary.leaf) || pair.callback.leaf != nil && !pair.callback.matches(id) {
			return nil, classError(codes.Unauthenticated)
		}
		if pair.callback.leaf == nil {
			pair.callback = id
		}
		return map[string]string{proofHeader: string(pair.proof(pluginProof))}, nil
	})
	var trailer metadata.MD
	reply := rp.NewUtilityTransportEnvelope(new(healthpb.HealthCheckResponse), admitProbeReply)
	err := conn.Invoke(linkedLifetime(ctx), healthpb.Health_Check_FullMethodName, &healthpb.HealthCheckRequest{}, reply,
		grpc.PerRPCCredentials(auth), grpc.Trailer(&trailer),
		grpc.MaxCallSendMsgSize(cw.MaxFrameBytes), grpc.MaxCallRecvMsgSize(cw.MaxFrameBytes))
	if err != nil {
		return nil, ProviderError(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if reply.AdmissionError() != nil || pair.callback.leaf == nil || !pair.verifies(hostProof, trailer.Get(proofHeader)) {
		return nil, classError(codes.Unauthenticated)
	}
	return &pair, nil
}

func admitProbeReply(data []byte) error {
	// HealthCheckResponse.status (field 1, varint) = SERVING. No other
	// fields or duplicate occurrences belong in an acknowledgement.
	if len(data) != 2 || data[0] != 0x08 || data[1] != byte(healthpb.HealthCheckResponse_SERVING) {
		return classError(codes.Unauthenticated)
	}
	return nil
}
