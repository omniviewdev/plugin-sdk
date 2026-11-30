package credential

import (
	"context"
	"reflect"
	"slices"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/internal/credentialwire/channel"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	rp "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// The client lock protects the offer, both channel pins and lifetime. An
// invalidated agreement cannot revive a bind by negotiating the same roles.
type hostBinding struct {
	owner      *PluginClient
	manager    *Manager
	generation uint64
	gen        *bindGeneration
	channels   channelPair
	callback   context.Context // tagged lifetime of the socket that proved the callback
	live       bool
	stopped    bool
	server     *grpc.Server
	done       chan struct{}
	cancel     context.CancelFunc
	unfollow   func() bool
}

func (p *PluginClient) pinnedLocked() bool {
	b := p.binding
	return b != nil && !b.stopped && b.generation == p.generation && b.manager == p.manager && p.manager != nil &&
		p.owner != "" && slices.Contains(p.features, protocol.FeatureMaterial) &&
		slices.Contains(p.features, protocol.FeatureHostCallback)
}

func (p *PluginClient) boundLocked() bool {
	return p.pinnedLocked() && p.binding.live && p.binding.gen.check() == nil
}

func (p *PluginClient) currentBind() *bindGeneration {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if !p.boundLocked() {
		return nil
	}
	return p.binding.gen
}

func (p *PluginClient) capturePrimary(id tlsChannel) (map[string]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	b := p.binding
	if !p.pinnedLocked() || b.live || p.observer == nil || id.observer != p.observer ||
		b.channels.primary.leaf != nil && !b.channels.primary.matches(id) {
		return nil, classError(codes.Unauthenticated)
	}
	if socket := p.observer.original(); socket == nil || socket.Err() != nil {
		return nil, classError(codes.Unauthenticated)
	}
	b.channels.primary = id
	return nil, nil //nolint:nilnil // Authentication only; no application headers.
}

func (p *PluginClient) checkPrimary(id tlsChannel) (map[string]string, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if !p.boundLocked() || !p.binding.channels.primary.matches(id) {
		return nil, classError(codes.Unauthenticated)
	}
	return nil, nil //nolint:nilnil // Authentication only; no application headers.
}

func (p *PluginClient) admitsCallback(ctx context.Context) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if !p.boundLocked() {
		return false
	}
	id, ok := incomingChannel(ctx)
	return ok && p.binding.channels.callback.matches(id)
}

func missingHostService(service HostService) bool {
	v := reflect.ValueOf(service)
	if !v.IsValid() {
		return true
	}
	kind := v.Kind()
	return (kind == reflect.Chan || kind == reflect.Func || kind == reflect.Interface ||
		kind == reflect.Map || kind == reflect.Pointer || kind == reflect.Slice) && v.IsNil()
}

// ServeCredentials binds the dedicated host callback after negotiation and an
// installed-owner declaration pin. Both ends must verify mutual TLS on both
// exact connections. Binding authorizes no source, lease or prompt.
//
// The context bounds the handshake, not the callback service. Call the
// idempotent stop at process retirement. Once binding starts, any failure is
// terminal: the plugin may have accepted even when its reply was lost. Stop
// using and retire that plugin process; do not retry, re-dispense or reuse it
// after an uncertain bind, connection loss or invalidated agreement.
func (p *PluginClient) ServeCredentials(ctx context.Context, service HostService) (func(), error) {
	if p == nil || p.primary == nil || p.broker == nil || p.bindRPC == nil || missingHostService(service) {
		return nil, classError(codes.FailedPrecondition)
	}
	ctx, cancel := context.WithTimeout(linkedLifetime(ctx), bindTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, ProviderError(err)
	}
	p.mu.Lock()
	if p.binding != nil || p.manager == nil || p.owner == "" || !slices.Contains(p.features, protocol.FeatureMaterial) ||
		!slices.Contains(p.features, protocol.FeatureHostCallback) {
		p.mu.Unlock()
		return nil, classError(codes.FailedPrecondition)
	}
	b := &hostBinding{owner: p, manager: p.manager, generation: p.generation, gen: newBindGeneration(p.lifetime),
		done: make(chan struct{}), cancel: cancel}
	p.binding = b
	b.unfollow = context.AfterFunc(b.gen.lifetime, b.stop)
	p.mu.Unlock()

	id := p.broker.NextId()
	if id == 0 {
		b.stop()
		return nil, classError(codes.FailedPrecondition)
	}
	ready := make(chan struct{})
	go func() {
		defer b.stop()
		p.broker.AcceptAndServe(id, func(opts []grpc.ServerOption) *grpc.Server {
			// No application middleware or generic health telemetry on the proof
			// probe. Keep the normal SDK server-wide frame budget; no credential
			// method uses a transport-level per-method receive override.
			s := grpc.NewServer(append(opts, grpc.StatsHandler(channel.ConnectionObserver{}),
				grpc.MaxRecvMsgSize(rp.MaxWireBytes), grpc.MaxSendMsgSize(rp.MaxWireBytes))...)
			registerHostServer(s, service, p.admitsCallback, &p.scopes, b.manager, p.clock, b.gen)
			b.registerProbe(s)
			p.mu.Lock()
			stopped := b.stopped
			if !stopped {
				b.server = s
			}
			p.mu.Unlock()
			if stopped {
				s.Stop()
			}
			close(ready)
			return s
		})
	}()
	select {
	case <-ready:
	case <-b.done:
		return nil, classError(codes.Unavailable)
	case <-ctx.Done():
		b.stop()
		return nil, ProviderError(ctx.Err())
	}
	v, err := p.bindRPC.Bind(ctx, &pb.BindRequest{
		Version: protocol.Version, BrokerId: id, ChannelAuthenticated: proto.Bool(true),
	})
	if err != nil {
		b.stop()
		return nil, ProviderError(err)
	}
	p.mu.Lock()
	if !p.pinnedLocked() || ctx.Err() != nil || v.GetVersion() != protocol.Version || b.callback == nil {
		cause := ctx.Err()
		p.mu.Unlock()
		b.stop()
		if cause != nil {
			return nil, ProviderError(cause)
		}
		return nil, classError(codes.FailedPrecondition)
	}
	if !b.gen.observe(b.callback, p.observer.original(), p.primary) {
		p.mu.Unlock()
		b.stop()
		return nil, classError(codes.Unauthenticated)
	}
	b.live, b.cancel = true, nil
	p.mu.Unlock()
	return b.stop, nil
}

func (b *hostBinding) stop() {
	p := b.owner
	p.mu.Lock()
	if b.stopped {
		p.mu.Unlock()
		return
	}
	b.gen.retire()
	b.stopped, b.live = true, false
	server, cancel, unfollow := b.server, b.cancel, b.unfollow
	b.server, b.cancel, b.unfollow, b.channels, b.callback = nil, nil, nil, channelPair{}, nil
	close(b.done)
	p.mu.Unlock()
	if unfollow != nil {
		unfollow()
	}
	if cancel != nil {
		cancel()
	}
	if server != nil {
		server.Stop()
	}
}

// Only Check exists on this broker, and only during the handshake. In
// particular it is not a general-purpose health, reflection or watch service.
func (b *hostBinding) registerProbe(reg grpc.ServiceRegistrar) {
	desc := healthpb.Health_ServiceDesc
	desc.Methods = []grpc.MethodDesc{{MethodName: "Check", Handler: b.probe}}
	desc.Streams = nil
	reg.RegisterService(&desc, &healthpb.UnimplementedHealthServer{})
}

//nolint:revive // grpc.MethodHandler requires the service argument before the context.
func (b *hostBinding) probe(
	_ any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor,
) (any, error) {
	id, ok := incomingChannel(ctx)
	socket := channel.ConnectionLifetime(ctx)
	if !ok || socket == nil || socket.Err() != nil {
		return nil, classError(codes.Unauthenticated)
	}
	p := b.owner
	p.mu.RLock()
	primary := b.channels.primary
	expected := p.pinnedLocked() && !b.live && primary.leaf != nil && id.leaf.Equal(primary.leaf)
	p.mu.RUnlock()
	pair := channelPair{primary: primary, callback: id}
	if !expected || !pair.verifies(pluginProof, metadata.ValueFromIncomingContext(ctx, proofHeader)) {
		return nil, classError(codes.Unauthenticated)
	}
	request := rp.NewUtilityTransportEnvelope(new(healthpb.HealthCheckRequest), admitProbeRequest)
	if dec(request) != nil || request.AdmissionError() != nil {
		return nil, classError(codes.InvalidArgument)
	}
	// Reserve exactly one exporter before preparing the acknowledgement.
	// grpc.SetTrailer only stages metadata, but needs no binding lock.
	p.mu.Lock()
	if !p.pinnedLocked() || b.live || b.channels.callback.leaf != nil && !b.channels.callback.matches(id) {
		p.mu.Unlock()
		return nil, classError(codes.Unauthenticated)
	}
	b.channels.callback = id
	p.mu.Unlock()
	if err := grpc.SetTrailer(ctx, metadata.Pairs(proofHeader, string(pair.proof(hostProof)))); err != nil {
		return nil, ProviderError(err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.pinnedLocked() || b.live {
		return nil, classError(codes.Unauthenticated)
	}
	b.callback = socket
	return &healthpb.HealthCheckResponse{Status: healthpb.HealthCheckResponse_SERVING}, nil
}

// The private broker probe accepts only the canonical empty request, not
// normalized duplicates or unknown fields. Other health services are unchanged.
func admitProbeRequest(data []byte) error {
	if len(data) != 0 {
		return classError(codes.InvalidArgument)
	}
	return nil
}
