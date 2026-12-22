// Package credential defines credential schemas, issuers, consumer slots and
// their go-plugin transport. Importing it links the same strict codec as
// importing pkg/sdk. Programs that need only metadata negotiation should
// import pkg/credential/protocol; that leaf does not install a codec.
// A plugin module outside this SDK must also select the SDK's gRPC fork with a
// replace directive, which Go does not inherit; see docs/resource-v2-api.md,
// "Source-session transport".
//
// The server checks callback results against declared types, schemas, limits
// and TTLs, keeps discovery metadata-only, and sanitizes callback errors.
// Protected replies must still meet the original call's contract after plugin
// middleware and synchronous telemetry. The host independently admits the reply
// bytes against its negotiated roles and pinned declarations.
package credential

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/omniviewdev/plugin-sdk/internal/credentialgen"
	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/internal/instanceclock"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	rp "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// PluginID identifies the credential capability in the lifecycle inventory.
const PluginID = "credential"

// transportClock embeds a private per-instance clock slot; only the in-module harness can set it.
type transportClock = instanceclock.Slot

// sourceConsumer marks the plugin as a consumer of credential sources; only the
// module-internal SDK registration can reach it.
type sourceConsumer = credentialgen.Consumer[sourceBinder] //nolint:unused // Marker method only credentialgen sees.

// Plugin exposes an immutable manager through go-plugin. On the host, use one
// instance per process and install its GRPCDialOption before dialing. Do not
// copy or reuse an instance after use.
type Plugin struct {
	plugin.NetRPCUnsupportedPlugin
	transportClock
	sourceConsumer //nolint:unused // See the alias.
	Impl           *Manager
	observer       dialObserver
}

// SlotNames returns the names of the consumer slots that the plugin declared at registration.
func (p *Plugin) SlotNames() []string {
	if p.Impl == nil {
		return nil
	}
	slots := p.Impl.inventory.GetSlots()
	names := make([]string, len(slots))
	for i, slot := range slots {
		names[i] = slot.GetName()
	}
	return names
}

// GRPCDialOption observes the lifetime of this process's primary connection.
// Add it to the go-plugin client's standard dial options on the host. Without
// the matching observer the credential bind fails closed. Other services,
// including their tracing and metrics, are unaffected.
func (p *Plugin) GRPCDialOption() grpc.DialOption {
	return grpc.WithStatsHandler(&p.observer)
}

// RegisterPlugin validates and snapshots declarations before installing any
// transport. Register once before Serve. Registration neither binds a channel
// nor grants authority to exchange material.
func RegisterPlugin(p *sdk.Plugin, opts PluginOpts) error {
	if p == nil {
		return errors.New("plugin is nil")
	}
	if _, found := p.GetPluginMap()[PluginID]; found {
		return errors.New("credential capability already registered")
	}
	manager, err := NewManager(p.GetPluginID(), opts)
	if err != nil {
		return err
	}
	p.RegisterCapability(PluginID, &Plugin{Impl: manager})
	return nil
}

// GRPCServer installs the credential service and its one-time binding on the
// primary go-plugin connection. Both check the transport before decoding.
// The server validates and sanitizes author callbacks inside the interceptor
// chain, then checks protected replies against the original request at delivery.
// The host independently admits the bytes it receives and checks the contract.
func (p *Plugin) GRPCServer(broker *plugin.GRPCBroker, s *grpc.Server) error {
	return p.registerServices(broker, s, instanceclock.Get(&p.transportClock))
}

func (p *Plugin) registerServices(broker *plugin.GRPCBroker, s *grpc.Server, clock timeutil.Clock) error {
	if p.Impl == nil {
		return errors.New("credential manager is nil")
	}
	server := &pluginServer{manager: p.Impl, clock: clock}
	registerServer(s, server)
	registerBinding(s, server, broker)
	return nil
}

// GRPCClient returns the host-side client for this connection. Negotiate and
// read Declarations using the expected installed owner before invoking a role.
func (p *Plugin) GRPCClient(lifetime context.Context, broker *plugin.GRPCBroker, c *grpc.ClientConn) (any, error) {
	client := &PluginClient{lifetime: lifetime, primary: c, observer: &p.observer,
		broker: broker, clock: instanceclock.Get(&p.transportClock)}
	conn := &credentialConn{ClientConnInterface: c, client: client}
	client.rpc = pb.NewCredentialPluginClient(conn)
	client.bindRPC = pb.NewCredentialBindingClient(conn)
	return client, nil
}

// The first successful offer fixes the roles. A different offer is refused;
// refusal on the bound socket also retires calls admitted under that agreement.
type agreement struct {
	mu       sync.RWMutex
	features []protocol.Feature
}

func (a *agreement) install(features []protocol.Feature) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.features != nil && !slices.Equal(a.features, features) {
		return classError(codes.FailedPrecondition)
	}
	a.features = features
	return nil
}

func (a *agreement) has(feature protocol.Feature) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return slices.Contains(a.features, feature)
}

// snapshot returns an independent copy of the agreed features, nil before the first offer.
func (a *agreement) snapshot() []protocol.Feature {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return slices.Clone(a.features)
}

type pluginServer struct {
	pb.UnimplementedCredentialPluginServer
	manager   *Manager
	agreement agreement
	clock     timeutil.Clock
}

// Only the three listed methods are metadata-only. Future RPCs must not
// inherit material access by omission. Check negotiation and authenticated
// bind before gRPC's generated handler even calls the request decoder.
func (s *pluginServer) admitMethod(ctx context.Context, method string) (*bindGeneration, error) {
	if method == methodNegotiate {
		return nil, nil //nolint:nilnil // Metadata-only method, no protected authority.
	}
	if !s.agreement.has(protocol.FeatureMaterial) {
		return nil, classError(codes.FailedPrecondition)
	}
	switch method {
	case "Declarations":
		return nil, nil //nolint:nilnil // Metadata-only method.
	case "Discover":
		if s.agreement.has(protocol.FeatureIssuers) {
			return nil, nil //nolint:nilnil // Metadata-only method.
		}
	default:
		g := s.manager.binding.primaryGeneration(ctx)
		if err := g.check(); err != nil {
			return nil, err
		}
		switch method {
		case "AttachSources":
			if s.agreement.has(protocol.FeatureSlots) && s.agreement.has(protocol.FeatureHostCallback) {
				return g, nil
			}
		case "Validate", methodDescribe, "Import":
			if s.agreement.has(protocol.FeatureTypes) {
				return g, nil
			}
		case methodIssue, methodRenew, methodRevoke, methodObserve:
			if s.agreement.has(protocol.FeatureIssuers) {
				return g, nil
			}
		default:
			return g, classError(codes.Unimplemented)
		}
		return g, classError(codes.FailedPrecondition)
	}
	return nil, classError(codes.FailedPrecondition)
}

func registerServer(reg grpc.ServiceRegistrar, s *pluginServer) {
	desc := pb.CredentialPlugin_ServiceDesc
	desc.Methods = slices.Clone(desc.Methods)
	for i, method := range desc.Methods {
		desc.Methods[i].Handler = s.guarded(method)
	}
	reg.RegisterService(&desc, s)
}

func (s *pluginServer) guarded(method grpc.MethodDesc) grpc.MethodHandler {
	return func(
		srv any, ctx context.Context, dec func(any) error, outer grpc.UnaryServerInterceptor,
	) (out any, err error) { //nolint:nonamedreturns // Deferred recovery replaces both results.
		clean, span := startServerTrace(ctx, method.MethodName)
		var g *bindGeneration
		var middleware *middlewareReply
		var pin primaryReplyPin
		defer func() {
			if recover() != nil {
				out, err = nil, classError(codes.Internal)
			}
			if g == nil {
				out, err = deliverMetadataReply(method.MethodName, out, err, span, nil)
				return
			}
			out, err = middleware.deliver(out, err, span, func(reply any, result error) error {
				if result == nil && middleware != nil {
					result = pin.interceptedError(s.manager, reply)
				}
				return s.releaseProtected(ctx, g, reply, result)
			})
		}()
		g, gateErr := s.admitMethod(ctx, method.MethodName)
		if gateErr != nil {
			return nil, gateErr
		}
		if g != nil {
			pin.method, pin.audience = method.MethodName, s.agreement.has(protocol.FeatureAudience)
			pin.aws = s.agreement.has(protocol.FeatureAWSCredentials)
			pin.handle = s.agreement.has(protocol.FeatureRevocationHandle)
			var cancel context.CancelFunc
			clean, cancel = followRetirement(clean, g.lifetime)
			defer cancel()
			if outer != nil {
				middleware = new(middlewareReply)
			}
		}
		intercept := s.callbackInterceptor(ctx, outer, g, middleware, &pin)
		out, err = method.Handler(srv, clean, s.requestDecoder(method.MethodName, dec), intercept)
		// A refusal on an unrelated connection must not revoke another
		// socket's authority. Confirm the actual TLS pin, not its certificate.
		if err != nil && method.MethodName == methodNegotiate && s.manager.binding.primaryGeneration(ctx) != nil {
			_ = s.manager.binding.close()
		}
		return out, err
	}
}

// requestDecoder admits a request frame and then refuses what this plugin did not
// negotiate with the host, as a peer that predates the feature would: a field the
// agreement does not admit is an invalid argument before any native code runs.
func (s *pluginServer) requestDecoder(method string, dec func(any) error) func(any) error {
	admit := credentialDecoder(dec)
	return func(v any) error {
		if err := admit(v); err != nil {
			return err
		}
		switch r := v.(type) {
		case *pb.IssueRequest:
			if r.GetParameters() != nil && !s.agreement.has(protocol.FeatureParameters) {
				return classError(codes.InvalidArgument)
			}
		case *pb.LeaseOperation:
			// Renew has always taken inputs. Revoke and Observe take them only by agreement.
			if len(r.GetInputs()) != 0 && (method == methodRevoke || method == methodObserve) &&
				!s.agreement.has(protocol.FeatureLeaseInputs) {
				return classError(codes.InvalidArgument)
			}
			// The revocation handle belongs to Revoke and Observe, and only by agreement.
			if len(r.GetRevocationHandle()) != 0 && (method != methodRevoke && method != methodObserve ||
				!s.agreement.has(protocol.FeatureRevocationHandle)) {
				return classError(codes.InvalidArgument)
			}
		}
		return nil
	}
}

// A completed transport result may outlive its caller at a client. A server
// still handing a result to gRPC cannot publish it for an already-ended RPC.
func (s *pluginServer) releaseProtected(ctx context.Context, g *bindGeneration, reply any, result error) error {
	done := ctx.Done()
	var interrupted bool
	err := g.result(nil, func() error {
		interrupted = rpcEnded(done)
		if !interrupted && result == nil {
			if r, ok := reply.(*pb.IssueResult); ok && r.GetIssued() != nil {
				return serverExpiryError(r.GetIssued().GetExpiry(), s.clock)
			}
		}
		return result
	})
	if interrupted {
		return ProviderError(ctx.Err())
	}
	return err
}

func rpcEnded(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}

// Keep immutable declarations and scalar facts from the decoded request, never
// the mutable request or another copy of its material, handles or document.
type primaryReplyPin struct {
	method   string // Empty only for metadata.
	issuer   *pb.Issuer
	typeID   string
	received time.Time
	ttl      time.Duration
	allowed  bool
	audience bool // The host negotiated credential.audience.v1.
	aws      bool // The host negotiated credential.aws-credentials.v1.
	handle   bool // The host negotiated credential.revocation-handle.v1.
}

// A successful interceptor shortcut cannot borrow another type's handler,
// issuer capability or declared input. The wire decoder already checked
// source counts, uniqueness and syntax. Do not invoke a native validator.
func (p *primaryReplyPin) requestAllowed(s *pluginServer, req any) bool {
	switch r := req.(type) {
	case *pb.TypedMaterial:
		p.typeID = r.GetTypeId()
		d := s.manager.typeDeclaration(p.typeID)
		return d != nil && (p.method != methodDescribe || d.GetDescribes()) &&
			s.manager.checkMaterial(p.typeID, r.GetMaterial().GetFields()) == nil
	case *pb.ImportRequest:
		return s.manager.typeDeclaration(r.GetTypeId()).GetImports()
	case *pb.SourceSet:
		return declaresRequestSources(s.manager.inventory.GetSlots(), r.GetSlots())
	case *pb.IssueRequest:
		return p.issuerRequestAllowed(s, r)
	case *pb.LeaseOperation:
		if p.method == methodRenew {
			return len(r.GetRevocationHandle()) == 0 && p.issuer.GetRenews() && p.issuerRequestAllowed(s, r)
		}
		_, valid := readDuration(r.GetMaxTtl())
		return valid && len(r.GetProtectedPromptAnswer()) == 0 && p.leaseInputsAllowed(s, r) &&
			admitsLeaseAddress(p.issuer, p.handle, r) &&
			(p.method == methodRevoke && p.issuer.GetRevokes() || p.method == methodObserve && p.issuer.GetObserves())
	}
	return false
}

func (p *primaryReplyPin) issuerRequestAllowed(s *pluginServer, r issuerCallFrame) bool {
	d := p.issuer
	if issue, ok := r.(*pb.IssueRequest); ok && d != nil && !admitsParameters(d, issue.GetParameters().GetFields()) {
		return false
	}
	return d != nil && checkIssuerCall(d, r) == nil && declaresRequestSources(d.GetRequires(), r.GetInputs()) &&
		(!issuerNeedsHost(d) || s.agreement.has(protocol.FeatureHostCallback)) &&
		(len(d.GetInteractionKinds()) == 0 || s.agreement.has(protocol.FeaturePrompt))
}

// Revoke and Observe take inputs only after credential.lease-inputs.v1, and only
// those the issuer declares; they need the host callback for them, as Renew does.
func (p *primaryReplyPin) leaseInputsAllowed(s *pluginServer, r *pb.LeaseOperation) bool {
	return len(r.GetInputs()) == 0 ||
		s.agreement.has(protocol.FeatureLeaseInputs) && s.agreement.has(protocol.FeatureHostCallback) &&
			p.issuer != nil && declaresRequestSources(p.issuer.GetRequires(), r.GetInputs())
}

func declaresRequestSources(slots []*pb.Slot, sources []*pb.Source) bool {
	for _, source := range sources {
		if declaredSourceSlot(slots, source.GetSlot()) == nil {
			return false
		}
	}
	return true
}

func (p *primaryReplyPin) interceptedError(m *Manager, out any) error {
	if err := interceptedReplyAdmission(p.method, out); err != nil {
		return err
	}
	if !p.allowed {
		return classError(codes.DataLoss)
	}
	switch r := out.(type) {
	case *pb.IssueResult:
		if len(r.GetIssued().GetTarget()) != 0 && !p.audience {
			return classError(codes.DataLoss) // The host did not negotiate an audience.
		}
		// Enforce both TTL horizons from original request receipt. The bind
		// fence separately checks the remaining lifetime at publication.
		_, err := readResult(m, p.issuer, r, p.received, p.received, p.ttl, p.handle)
		return err
	case *pb.Description:
		if r.GetMetadata().GetTypeId() != p.typeID {
			return classError(codes.DataLoss)
		}
	case *pb.ImportDrafts:
		// An importer can propose several types, including canonical ones.
		for _, draft := range r.GetCredentials() {
			typeID := draft.GetMetadata().GetTypeId()
			if m.checkMaterial(typeID, draft.GetMaterial().GetFields()) != nil || typeID == cw.AWSCredentials && !p.aws {
				return classError(codes.DataLoss)
			}
		}
	case *pb.Observation:
		if _, valid := observationTime(r.GetObservedAt()); !valid {
			return classError(codes.DataLoss)
		}
	}
	return nil
}

func credentialDecoder(dec func(any) error) func(any) error {
	return func(v any) error {
		msg, ok := v.(proto.Message)
		if !ok {
			return classError(codes.Internal)
		}
		env := rp.NewTransportEnvelope(msg, false)
		if err := dec(env); err != nil {
			if errorClass(err) == codes.ResourceExhausted {
				return classError(codes.ResourceExhausted)
			}
			return classError(codes.InvalidArgument)
		}
		if env.AdmissionError() != nil {
			return classError(codes.InvalidArgument)
		}
		return nil
	}
}

// Middleware can shorten a protected call, but cannot replace the original
// RPC's cancellation or the generation admitted before decoding on either channel.
type protectedDispatchLifetime struct {
	context.Context
	original   context.Context
	shorter    context.Context // The replacing middleware context, if any.
	generation *bindGeneration
}

func (c protectedDispatchLifetime) Err() error {
	if err := c.original.Err(); err != nil {
		return err
	}
	if c.shorter != nil {
		if err := c.shorter.Err(); err != nil {
			return err
		}
	}
	return c.Context.Err()
}

func (c protectedDispatchLifetime) shorterDone() <-chan struct{} {
	if c.shorter != nil {
		return c.shorter.Done()
	}
	return nil
}

// Inspect the admitted generation and the original RPC directly. Neither
// retirement nor cancellation has to reach a joined child before it is final.
func checkProtectedDispatch(ctx context.Context) error {
	if c, ok := ctx.(protectedDispatchLifetime); ok {
		original, shortened, joined := c.original.Done(), c.shorterDone(), c.Done()
		if err := c.generation.check(); err != nil {
			return err
		}
		select {
		case <-original:
		case <-shortened:
		case <-joined:
		default:
			return nil
		}
	}
	return ProviderError(ctx.Err())
}

func constrainProtectedDispatch(
	original, dispatch context.Context, g *bindGeneration, next grpc.UnaryHandler,
) grpc.UnaryHandler {
	return func(call context.Context, in any) (any, error) {
		if g == nil {
			return next(linkedLifetime(call), in) // Metadata needs only value sanitization.
		}
		var shorter context.Context
		if call != dispatch {
			shorter = call
			var cancel context.CancelFunc
			call, cancel = joinSourceCall(call, dispatch)
			defer cancel()
		}
		call = protectedDispatchLifetime{Context: linkedLifetime(call), original: original, shorter: shorter, generation: g}
		if err := checkProtectedDispatch(call); err != nil {
			return nil, err
		}
		return next(call, in)
	}
}

func (s *pluginServer) callbackInterceptor(
	original context.Context, outer grpc.UnaryServerInterceptor, g *bindGeneration, middleware *middlewareReply,
	pin *primaryReplyPin,
) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		pin.issuer = requestIssuer(s.manager, req)
		if pin.method == methodIssue || pin.method == methodRenew {
			pin.received = s.clock.Now() // Before middleware or issuer work.
			op, ok := req.(interface{ GetMaxTtl() *durationpb.Duration })
			if !ok {
				return nil, classError(codes.InvalidArgument)
			}
			if pin.ttl, ok = readDuration(op.GetMaxTtl()); !ok {
				return nil, classError(codes.InvalidArgument)
			}
		}
		if middleware != nil {
			pin.allowed = pin.requestAllowed(s, req)
		}
		// The callback is checked before logging or other middleware sees its return.
		h = constrainProtectedDispatch(original, ctx, g, h)
		safe := func(call context.Context, in any) (any, error) {
			out, err := s.safeDispatch(call, in, h, requestIssuer(s.manager, in), pin)
			if g != nil {
				return deliverProtected(g, out, out, err) // Still exclusively SDK-owned.
			}
			return out, err
		}
		if outer == nil {
			return safe(ctx, req)
		}
		next := safe
		if middleware != nil {
			next = func(call context.Context, in any) (any, error) { return middleware.dispatch(call, in, safe) }
		}
		out, err := outer(ctx, req, info, next)
		return out, serverError(err, pin.issuer.GetRequires())
	}
}

// Named results let recovery replace both a partial reply and a panic value.
//
//nolint:nonamedreturns // Panic recovery replaces both results.
func (s *pluginServer) safeDispatch(
	ctx context.Context, in any, handler grpc.UnaryHandler, issuer *pb.Issuer, pin *primaryReplyPin,
) (out any, err error) {
	defer func() {
		if recover() != nil {
			out, err = nil, classError(codes.Internal)
		}
	}()
	out, err = handler(ctx, in)
	if err != nil {
		return nil, serverError(err, issuer.GetRequires())
	}
	if lease, ok := out.(*pb.IssueResult); ok && !s.admitsLease(issuer, in, lease, pin.received) {
		return nil, classError(codes.DataLoss)
	}
	if pin.method != "" {
		// Check the author's complete frame before detaching it, without
		// serializing material merely to validate the Go projection.
		if interceptedReplyAdmission(pin.method, out) != nil {
			return nil, refusedResult(pin.method == methodIssue || pin.method == methodRenew ||
				pin.method == methodRevoke || pin.method == methodObserve)
		}
	} else if msg, ok := out.(proto.Message); !ok || !admitFrame(msg) {
		_, discovered := out.(*pb.Candidates)
		return nil, refusedResult(discovered)
	}
	detachNativeReply(out)
	return out, nil
}

// refusedResult is the class of a result the SDK refuses to deliver. An issuer's own result is never one
// the host can get by asking again, so it is DataLoss, the class the host's SDK uses for an issued result
// it refuses. Anything else here is a fault of the SDK, which stays Internal.
func refusedResult(issuerResult bool) error {
	if issuerResult {
		return classError(codes.DataLoss)
	}
	return classError(codes.Internal)
}

// admitFrame checks locally built messages, never marshaling an oversized one.
// The receiver independently admits the bytes its peer actually transmits.
func admitFrame(message proto.Message) bool {
	return frameAdmission(message) == nil
}

func frameAdmission(message proto.Message) error {
	if message == nil || !message.ProtoReflect().IsValid() {
		return classError(codes.DataLoss)
	}
	if proto.Size(message) > cw.MaxFrameBytes {
		return classError(codes.ResourceExhausted)
	}
	data, err := proto.Marshal(message)
	defer clear(data)
	if err != nil || rp.ValidateWire(data, message.ProtoReflect().Descriptor()) != nil {
		return classError(codes.DataLoss)
	}
	return nil
}
