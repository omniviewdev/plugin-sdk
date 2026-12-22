package credential

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"slices"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"
	"google.golang.org/protobuf/proto"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

type hostServer struct {
	pb.UnimplementedCredentialHostServer
	service  HostService
	releaser LeaseReleaser // The service's optional release hook; nil when it has none.
	gen      *bindGeneration
	admits   func(context.Context) bool
	scope    *callbackScopes
	manager  *Manager
	clock    timeutil.Clock
	agreed   []protocol.Feature // The features negotiated for this bind; none beyond the first release by default.
}

// hostServerOption adjusts one host callback server.
type hostServerOption func(*hostServer)

func withAgreement(features []protocol.Feature) hostServerOption {
	return func(s *hostServer) { s.agreed = features }
}

func registerHostServer(reg grpc.ServiceRegistrar, service HostService, admits func(context.Context) bool,
	scope *callbackScopes, manager *Manager, clock timeutil.Clock, gen *bindGeneration, opts ...hostServerOption,
) {
	s := &hostServer{service: service, admits: admits, scope: scope, manager: manager, clock: clock, gen: gen}
	for _, opt := range opts {
		opt(s)
	}
	s.releaser, _ = service.(LeaseReleaser)
	d := pb.CredentialHost_ServiceDesc
	d.Methods, d.Streams = slices.Clone(d.Methods), slices.Clone(d.Streams)
	for i, m := range d.Methods {
		d.Methods[i].Handler = s.guardUnary(m, "/"+d.ServiceName+"/"+m.MethodName)
	}
	for i, m := range d.Streams {
		d.Streams[i].Handler = s.guardStream(m.Handler, "/"+d.ServiceName+"/"+m.StreamName)
	}
	reg.RegisterService(&d, s)
}

// targetAllowed reports whether a request's target is one this bind admits: none, or claims which the
// plugin negotiated credential.target.v1 to send and which the peers admit (the one kind origin, in
// canonical form). A host that predates the feature would not read the field at all.
func (s *hostServer) targetAllowed(r *pb.SourceRequest) bool {
	return len(r.GetTarget()) == 0 ||
		slices.Contains(s.agreed, protocol.FeatureTarget) && admitsWireTarget(r.GetTarget())
}

// requestDecoder admits a callback frame and then refuses a target this bind does not admit: an invalid
// argument before the scope index or the host's service sees the request.
func (s *hostServer) requestDecoder(dec func(any) error) func(any) error {
	admit := credentialDecoder(dec)
	return func(v any) error {
		if err := admit(v); err != nil {
			return err
		}
		if r, ok := v.(*pb.SourceRequest); ok && !s.targetAllowed(r) {
			return classError(codes.InvalidArgument)
		}
		return nil
	}
}

// Neither the bind indication nor the broker ID proves who sent this RPC.
// Check the actual transport's verified TLS state and the binding's exact
// channel pin before handing anything to gRPC's request decoder.
func (s *hostServer) authenticated(ctx context.Context) bool {
	p, ok := peer.FromContext(ctx)
	return s.gen.check() == nil && ok && p != nil && verifiedPeer(p.AuthInfo) && s.admits != nil && s.admits(ctx)
}

func (s *hostServer) guardUnary(method grpc.MethodDesc, path string) grpc.MethodHandler {
	return func(
		srv any, ctx context.Context, dec func(any) error, outer grpc.UnaryServerInterceptor,
	) (out any, err error) { //nolint:nonamedreturns // Recovery replaces the result before the final span.
		clean, span := startServerTrace(ctx, path)
		var pin hostCallScope
		var middleware *middlewareReply
		defer func() {
			if recover() != nil {
				out, err = nil, classError(codes.Internal)
			}
			out, err = middleware.deliver(out, err, span, func(reply any, result error) error {
				return s.deliveryError(ctx, pin, method.MethodName, middleware != nil, reply, result)
			})
		}()
		if !s.authenticated(ctx) {
			return nil, classError(codes.Unauthenticated)
		}
		if outer != nil {
			middleware = new(middlewareReply)
		}
		clean, cancel := followRetirement(clean, s.gen.lifetime)
		defer cancel()
		out, err = method.Handler(srv, clean, s.requestDecoder(dec), s.intercept(ctx, outer, &pin, middleware))
		return out, err
	}
}

// The actual TLS pin is immutable for one RPC. Final publication shares the
// bind → scope-index lock order with AttachSources; native work is already done.
func (s *hostServer) deliveryError(ctx context.Context, pin hostCallScope, method string, intercepted bool,
	out any, err error,
) error {
	if s.admits == nil || !s.admits(ctx) || s.gen == nil {
		return classError(codes.Unauthenticated)
	}
	if intercepted && err == nil {
		err = interceptedReplyAdmission(method, out)
	}
	var keys leaseHandleKeys
	var handles int
	var expiry *pb.Expiry
	if method == "Get" && err == nil {
		r, ok := out.(*pb.LeaseReply)
		e := r.GetEnvelope()
		switch {
		case !ok || r == nil:
			err = classError(codes.DataLoss)
		case intercepted:
			err = s.interceptedGetError(pin, r)
		}
		if err == nil {
			if keys.compile(e.GetLeaseHandle(), e.GetParentLeases()) {
				handles, expiry = 1+len(e.GetParentLeases()), e.GetExpiry()
			} else {
				err = classError(codes.Internal)
			}
		}
	}
	return s.publish(ctx, pin.life, keys[:handles], expiry, err)
}

// Custody of the material backing says nothing about the envelope middleware
// returns. Admit its metadata as wire, and check its material in place without
// serializing or cloning those bytes. The receiver still admits the actual wire.
func leaseReplyAdmission(r *pb.LeaseReply) error {
	e, m := r.GetEnvelope(), r.GetMaterial()
	if proto.Size(r) > cw.MaxFrameBytes {
		return classError(codes.ResourceExhausted)
	}
	if r.GetVersion() != contract.CredentialWire || e == nil || m == nil ||
		len(r.ProtoReflect().GetUnknown()) != 0 || len(m.ProtoReflect().GetUnknown()) != 0 ||
		len(m.GetFields()) > cw.MaxMaterialFields {
		return classError(codes.DataLoss)
	}
	for name, value := range m.GetFields() {
		if !cw.ValidFieldName(name) || len(value) > cw.MaxMaterialBytes {
			return classError(codes.DataLoss)
		}
	}
	// Unknown bytes can encode an additional known field, e.g. another parent
	// handle that the Go projection would not check against the source index.
	if err := rejectUnknownReplyFields(e); err != nil {
		return err
	}
	return frameAdmission(e)
}

func (s *hostServer) interceptedGetError(pin hostCallScope, r *pb.LeaseReply) error {
	e := r.GetEnvelope()
	expiry, _, ttl, ok := readLeaseTiming(e)
	at, finite := expiry.ExpiresAt()
	if !ok || ttl > 0 && (!finite || at.After(s.clock.Now().Add(ttl))) {
		return classError(codes.DataLoss)
	}
	if len(pin.slots) != 1 || !s.manager.acceptsSourceMaterial(pin.slots[0], e.GetTypeId(), r.GetMaterial().GetFields()) {
		return classError(codes.Internal)
	}
	return nil
}

func (s *hostServer) publish(ctx, life context.Context, handles [][sha256.Size]byte, expiry *pb.Expiry,
	err error,
) error {
	// Classifying the initiating caller's cancellation may call its Err method.
	// Do so outside SDK locks. If it first closes during lock acquisition,
	// repeat once with its immutable reason rather than publishing stale data.
	done := ctx.Done()
	var withdrawn error
	for {
		if life != nil && !scopeActive(life) {
			withdrawn = scopeRefusal(life)
		}
		s.gen.mu.Lock()
		if s.scope != nil {
			s.scope.mu.RLock()
		}
		current, interrupted := life == nil || scopeActive(life), false
		switch {
		case !s.gen.liveLocked():
			err = classError(codes.Unauthenticated)
		case !current:
			err = withdrawn
		case rpcEnded(done):
			interrupted = true // Classify the RPC outside both SDK locks.
		case err == nil && len(handles) != 0:
			err = s.leasePublicationErrorLocked(handles, expiry)
		}
		if s.scope != nil {
			s.scope.mu.RUnlock()
		}
		s.gen.mu.Unlock()
		if interrupted {
			return ProviderError(ctx.Err())
		}
		if current || err != nil {
			return err
		}
	}
}

func (s *hostServer) leasePublicationErrorLocked(handles [][sha256.Size]byte, expiry *pb.Expiry) error {
	if s.scope == nil || !s.scope.permitsHandlesLocked(handles) {
		return classError(codes.Internal)
	}
	return serverExpiryError(expiry, s.clock)
}

// Expiring an issuer attempt normally withdraws its callback authority. If
// the primary operation itself was interrupted, preserve that class instead.
// Do not expose a caller's cancellation cause or a stale failure target.
func scopeRefusal(life context.Context) error {
	if op, ok := life.(*issuerScopeLifetime); ok {
		if err := op.interrupted(); err != nil {
			return ProviderError(err)
		}
	}
	cause := context.Cause(life)
	switch {
	case errors.Is(cause, classError(codes.Canceled)):
		return classError(codes.Canceled)
	case errors.Is(cause, classError(codes.DeadlineExceeded)):
		return classError(codes.DeadlineExceeded)
	default:
		return classError(codes.PermissionDenied)
	}
}

type hostCallScope struct {
	life      context.Context
	slots     []*pb.Slot
	operation *callbackOperation
	input     bool // An issuer input: it reports no target.
}

func wirePromptKind(r *pb.PromptRequest) PromptKind {
	switch {
	case r.GetDeviceCode() != nil:
		return KindDeviceCode
	case r.GetOpenUrl() != nil:
		return KindOpenURL
	case r.GetFormMfa() != nil:
		return KindFormMFA
	case r.GetApprovalPending() != nil:
		return KindApprovalPending
	default:
		return ""
	}
}

func (s *hostServer) pin(req any) (hostCallScope, bool) {
	if s.scope != nil {
		switch r := req.(type) {
		case *pb.SourceRequest:
			return sourceCallScope(s.scope.lookup(r.GetSourceRef(), false))
		case *pb.Rejection:
			return sourceCallScope(s.scope.lookup(r.GetSourceRef(), true))
		case *pb.PromptRequest:
			if op := s.scope.forPrompt(r.GetOperationId(), wirePromptKind(r)); op != nil {
				return hostCallScope{operation: op, life: op.life, slots: op.issuer.GetRequires()}, true
			}
		}
	}
	return hostCallScope{}, false
}

func sourceCallScope(pin *scopedRef) (hostCallScope, bool) {
	if pin == nil {
		return hostCallScope{}, false
	}
	return hostCallScope{life: pin.life, slots: pin.slot[:], input: pin.issuerInput}, true
}

// Compare installations, not names. A new binding or a resumed operation
// may have the very same declaration as one retired during an upstream call.
func (p hostCallScope) current(scope *callbackScopes, req any) bool {
	if p.life.Err() != nil {
		return false
	}
	switch r := req.(type) {
	case interface{ GetSourceRef() []byte }:
		return p.operation == nil && scope.stillSource(r.GetSourceRef(), p.slots)
	case *pb.PromptRequest:
		return p.operation != nil && scope.forPrompt(r.GetOperationId(), wirePromptKind(r)) == p.operation
	default:
		return false
	}
}

func (s *hostServer) intercept(
	original context.Context, outer grpc.UnaryServerInterceptor, installation *hostCallScope, middleware *middlewareReply,
) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		p, ok := s.pin(req)
		if !ok {
			return nil, classError(codes.PermissionDenied)
		}
		*installation = p
		ctx, cancel := followRetirement(ctx, p.life)
		defer cancel()
		dispatch := constrainProtectedDispatch(original, ctx, s.gen, func(joined context.Context, in any) (any, error) {
			admitted, protected := joined.(protectedDispatchLifetime)
			if !protected {
				return nil, classError(codes.Unauthenticated)
			}
			life := hostDispatchLifetime{protectedDispatchLifetime: admitted, installation: p.life}
			return p.dispatch(life, s, in, h)
		})
		// Recover inside middleware, including when its replacement context panics.
		next := func(call context.Context, in any) (out any, err error) { //nolint:nonamedreturns // Recovery replaces both.
			defer func() {
				if recover() != nil {
					out, err = nil, classError(codes.Internal)
				}
			}()
			return dispatch(call, in)
		}
		if outer == nil {
			return next(ctx, req)
		}
		out, err := outer(ctx, req, info, func(call context.Context, in any) (any, error) {
			return middleware.dispatch(call, in, next)
		})
		if !p.current(s.scope, req) {
			return nil, scopeRefusal(p.life)
		}
		return out, serverError(err, p.slots)
	}
}

func (p hostCallScope) dispatch(ctx hostDispatchLifetime, server *hostServer, in any, h grpc.UnaryHandler,
) (any, error) {
	if !p.current(server.scope, in) {
		return nil, scopeRefusal(p.life)
	}
	// The decoder checked the target before any middleware ran: check the request which reaches the
	// host's service, whoever changed it. An issuer input reports no target at all.
	if r, ok := in.(*pb.SourceRequest); ok && (!server.targetAllowed(r) || p.input && len(r.GetTarget()) != 0) {
		return nil, classError(codes.InvalidArgument)
	}
	out, err := h(ctx, in)
	if !p.current(server.scope, in) {
		wipeProtectedMessage(out)
		return nil, scopeRefusal(p.life)
	}
	if fence := ctx.check(); fence != nil {
		wipeProtectedMessage(out)
		return nil, fence
	}
	if err != nil {
		return nil, serverError(err, p.slots)
	}
	return out, nil
}

type hostDispatchLifetime struct {
	protectedDispatchLifetime
	installation context.Context
}

// A scope lookup or the bind lock can park dispatch. Check the original RPC
// and generation after that wait, then the irrevocable installation itself;
// neither fence depends on cancellation reaching the native child in time.
func (c hostDispatchLifetime) check() error {
	life := c.installation
	if life == nil {
		return classError(codes.PermissionDenied)
	}
	done := life.Done()
	err := checkProtectedDispatch(c.protectedDispatchLifetime)
	if errors.Is(err, classError(codes.Unauthenticated)) {
		return err
	}
	// An issuer receipt or its initiating RPC can withdraw authority before
	// cancellation reaches the installation. A source's own Done is final.
	if op, ok := life.(*issuerScopeLifetime); ok && !scopeActive(op) {
		return scopeRefusal(life)
	}
	select {
	case <-done:
		return scopeRefusal(life)
	default:
		return err
	}
}

func checkHostNative(ctx context.Context) error {
	if call, ok := ctx.(hostDispatchLifetime); ok {
		return call.check()
	}
	return classError(codes.Unauthenticated)
}

func (s *hostServer) Get(ctx context.Context, r *pb.SourceRequest) (*pb.LeaseReply, error) {
	ref := bytes.Clone(r.GetSourceRef())
	target := convertList(r.GetTarget(), fromClaim) // Nil when the consumer reports none.
	if err := checkHostNative(ctx); err != nil {
		return nil, err
	}
	l, err := s.service.Get(ctx, ref, target)
	if err != nil {
		return nil, err
	}
	return s.frameLease(r.GetSourceRef(), l)
}

// frameLease is the only place the SDK reads the host's lease. It checks it and
// copies what it sends, then hands the value back to the host exactly once, on
// every exit including a panic, as the last thing it does with it. The reply
// never shares storage with the host's value. A release that fails withholds
// the reply and wipes the SDK's own copy.
func (s *hostServer) frameLease(
	ref []byte, l Lease,
) (reply *pb.LeaseReply, err error) { //nolint:nonamedreturns // The release runs on every exit, even a panic.
	defer func() {
		if s.release(l) != nil {
			if reply != nil {
				wipeProtectedMessage(reply)
			}
			reply, err = nil, classError(codes.Internal)
		}
	}()
	slots := s.scope.forSource(ref)
	if len(slots) != 1 {
		return nil, classError(codes.PermissionDenied)
	}
	if !s.scope.admitsHandles(l.Handle, l.ParentLeases) || !s.manager.acceptsSourceLease(slots[0], l, s.clock.Now()) {
		return nil, classError(codes.Internal)
	}
	if reply = leaseFrame(l); reply != nil {
		return reply, nil
	}
	return nil, classError(codes.Internal)
}

// release returns the host's value through its optional LeaseReleaser. A panic
// in host code must not skip the caller's cleanup: report it as a failure.
func (s *hostServer) release(l Lease) (err error) {
	if s.releaser == nil {
		return nil
	}
	defer func() {
		if recover() != nil {
			err = classError(codes.Internal)
		}
	}()
	s.releaser.ReleaseLease(l)
	return nil
}

func (s *hostServer) Invalidate(ctx context.Context, r *pb.Rejection) (*pb.Version, error) {
	ref, handle := bytes.Clone(r.GetSourceRef()), bytes.Clone(r.GetLeaseHandle())
	if err := checkHostNative(ctx); err != nil {
		return nil, err
	}
	err := s.service.Invalidate(ctx, ref, handle, r.GetRevision(), RejectionReason(r.GetReason()))
	if err != nil {
		return nil, err
	}
	return versionFrame(), nil
}

func (s *hostServer) Prompt(ctx context.Context, r *pb.PromptRequest) (*pb.PromptReply, error) {
	p, err := readPrompt(r)
	if err != nil {
		return nil, err
	}
	if err = checkHostNative(ctx); err != nil {
		return nil, err
	}
	d, err := s.service.Prompt(ctx, r.GetOperationId(), p)
	if err != nil {
		return nil, err
	}
	out := &pb.PromptReply{Version: contract.CredentialWire, Disposition: string(d)}
	if !admitFrame(out) {
		return nil, classError(codes.Internal)
	}
	return out, nil
}

// The generated Watch handler wraps our ServerStream but forwards its Context.
// Capture the installation once; a synchronous terminal span exporter must not
// extend its authority. Native code receives a stripped context, not this one.
type watchDeliveryContext struct {
	hostDispatchLifetime
	overflow <-chan struct{}
}

type admittedHostStream struct {
	grpc.ServerStream
	ctx    *watchDeliveryContext
	admits func(context.Context) bool
	decode func(func(any) error) func(any) error
}

func (s *admittedHostStream) Context() context.Context { return s.ctx }
func (s *admittedHostStream) RecvMsg(v any) error {
	return s.decode(s.ServerStream.RecvMsg)(v)
}

func (s *admittedHostStream) SendMsg(v any) error {
	if !s.admits(s.ctx.original) {
		return classError(codes.Unauthenticated)
	}
	// The channel predicate may block. Admit the frame only after it returns.
	// A transport send already admitted here may finish after retirement.
	if err := s.ctx.check(); err != nil {
		return err
	}
	select {
	case <-s.ctx.overflow:
		return classError(codes.ResourceExhausted)
	default:
	}
	return s.ServerStream.SendMsg(v)
}

func (s *hostServer) guardStream(next grpc.StreamHandler, path string) grpc.StreamHandler {
	return func(srv any, raw grpc.ServerStream) (err error) {
		call := raw.Context()
		clean, span := startServerTrace(call, path)
		delivery := &watchDeliveryContext{}
		var original context.Context
		defer func() {
			if recover() != nil {
				err = classError(codes.Internal)
			}
			_, err = (*middlewareReply)(nil).deliver(nil, err, span, func(_ any, result error) error {
				if original == nil {
					return classError(codes.Unauthenticated)
				}
				return s.deliveryError(original, hostCallScope{life: delivery.installation}, "Watch", false, nil, result)
			})
		}()
		// grpc-go calls stream interceptors outside the service descriptor.
		// Its transport stream retains the pre-interceptor RPC context even
		// through WithoutCancel. A peer or metadata copied to Background does
		// not carry this handle and cannot establish a Watch lifetime.
		transport := grpc.ServerTransportStreamFromContext(call)
		rpc, ok := transport.(interface{ Context() context.Context })
		if !ok || transport.Method() != path {
			return classError(codes.Unauthenticated)
		}
		original = rpc.Context()
		if original == nil || original.Done() == nil {
			return classError(codes.Unauthenticated)
		}
		if !s.authenticated(original) {
			return classError(codes.Unauthenticated)
		}
		deadline, limited := original.Deadline()
		offered, bounded := call.Deadline()
		var shorter context.Context
		if call.Done() != original.Done() || limited && (!bounded || deadline.Before(offered)) {
			shorter = call
			var release context.CancelFunc
			clean, release = joinSourceCall(clean, original)
			defer release()
		}
		clean, cancel := followRetirement(clean, s.gen.lifetime)
		defer cancel()
		delivery.protectedDispatchLifetime = protectedDispatchLifetime{
			Context: clean, original: original, generation: s.gen, shorter: shorter,
		}
		// The generated handler's first operation is RecvMsg. Never call it
		// on the raw stream, even for an already authenticated principal.
		return next(srv, &admittedHostStream{ServerStream: raw, ctx: delivery, admits: s.admits, decode: s.requestDecoder})
	}
}

const hostWatchQueue = 8

func replacementFrame(v Replacement) *pb.Replacement {
	f := &pb.Replacement{Version: contract.CredentialWire, Revision: v.Revision, Status: string(v.Status)}
	if !admitFrame(f) {
		return nil
	}
	return f
}

func (s *hostServer) Watch(r *pb.SourceRequest, stream pb.CredentialHost_WatchServer) (err error) {
	ref := r.GetSourceRef()
	if s.scope == nil {
		return classError(codes.PermissionDenied)
	}
	pin := s.scope.lookup(ref, true)
	if pin == nil {
		return classError(codes.PermissionDenied)
	}
	delivery, ok := stream.Context().(*watchDeliveryContext)
	if !ok {
		return classError(codes.Internal) // Only guardStream installs the transport send fence.
	}
	delivery.installation = pin.life
	slots := pin.slot[:]
	ctx, cancel := followRetirement(linkedLifetime(stream.Context()), pin.life)
	defer cancel()
	nativeRef := bytes.Clone(ref)
	target := convertList(r.GetTarget(), fromClaim) // Nil when the consumer reports none.
	if err = delivery.check(); err != nil {
		return err
	}
	first, updates, err := s.service.Watch(ctx, nativeRef, target)
	var readerDone chan struct{}
	defer func() {
		if readerDone != nil {
			<-readerDone // Join even if the host panics during Close.
		}
		if fence := delivery.check(); fence != nil {
			err = fence
		} else {
			err = serverError(err, slots)
		}
	}()
	if updates != nil {
		// A flow-controlled SendMsg uses the transport context, not our child.
		// Withdrawal must release the native subscription even while that send
		// is parked. Joining Close must not duplicate it or leak a panic.
		closeUpdates := sync.OnceValue(func() (closeErr error) {
			defer func() {
				if recover() != nil {
					closeErr = classError(codes.Internal)
				}
			}()
			return updates.Close()
		})
		unfollow := context.AfterFunc(ctx, func() { _ = closeUpdates() })
		defer func() {
			unfollow()
			cancel()
			if closeErr := closeUpdates(); err == nil {
				err = closeErr
			}
		}()
	}
	if err != nil {
		return err
	}
	frame := replacementFrame(first)
	if frame == nil || updates == nil {
		return classError(codes.Internal)
	}
	overflow := make(chan struct{})
	delivery.overflow = overflow
	readerDone = make(chan struct{})
	return delivery.deliver(ctx, cancel, stream, updates, frame, overflow, readerDone)
}

func (d *watchDeliveryContext) deliver(ctx context.Context, cancel context.CancelFunc,
	stream pb.CredentialHost_WatchServer, updates ReplacementStream,
	first *pb.Replacement, overflow chan struct{}, readerDone chan<- struct{},
) error {
	queue := make(chan *pb.Replacement, hostWatchQueue)
	var terminal error
	go func() {
		defer close(readerDone)
		defer close(queue)
		var full bool
		full, terminal = enqueueHostWatch(ctx, updates, first.GetRevision(), queue)
		if full {
			terminal = classError(codes.ResourceExhausted)
			close(overflow)
			cancel() // Stop upstream work even if a transport send is stalled.
		}
	}()
	// Only the handler touches the transport. Its first send is always the
	// atomic subscription snapshot. An in-flight send may finish on overflow;
	// drop the queue and return the terminal class as soon as it unblocks.
	if err := stream.Send(first); err != nil {
		return ProviderError(err)
	}
	for {
		select {
		case <-d.Done():
			return ProviderError(d.Err())
		case <-d.installation.Done():
			return classError(codes.PermissionDenied)
		case f, ok := <-queue:
			if !ok {
				return terminal // The channel close publishes the reader's result.
			}
			if err := stream.Send(f); err != nil {
				return ProviderError(err)
			}
		}
	}
}

func enqueueHostWatch(ctx context.Context, updates ReplacementStream, revision uint64,
	q chan<- *pb.Replacement,
) (full bool, err error) { //nolint:nonamedreturns // A producer panic is a terminal error, not queue overflow.
	defer func() {
		if recover() != nil {
			full, err = false, classError(codes.Internal)
		}
	}()
	for ctx.Err() == nil {
		v, recvErr := updates.Recv()
		if recvErr == io.EOF { //nolint:errorlint // Only a clean stream EOF means success.
			return false, nil
		}
		if recvErr != nil {
			return false, recvErr
		}
		if v.Revision <= revision {
			return false, classError(codes.Internal)
		}
		frame := replacementFrame(v)
		if frame == nil {
			return false, classError(codes.Internal)
		}
		revision = v.Revision
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case q <- frame:
		default:
			return true, nil
		}
	}
	return false, ctx.Err()
}
