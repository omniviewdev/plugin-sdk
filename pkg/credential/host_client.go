package credential

import (
	"context"
	"crypto/sha256"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	rp "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// Each generation or issuer input gets distinct receipt provenance. Native
// restarts of the same attachment share its observed revision, status and
// lease identity. No source retains a lease handle or material.
type sourceCursor struct {
	slot           *pb.Slot
	ref            []byte
	target         []*pb.Claim // What the consumer reports it sends this credential to; immutable once set.
	sharedRevision *sourceProgress
	revision       sourceProgress
}

func (c *sourceCursor) request() *pb.SourceRequest {
	return &pb.SourceRequest{Version: contract.CredentialWire, SourceRef: c.ref}
}

type sourceProgress struct {
	mu        sync.Mutex
	revision  uint64
	status    ReplacementStatus
	handle    [sha256.Size]byte
	hasHandle bool
	withdrawn bool
}

func (c *sourceCursor) progress() *sourceProgress {
	if c.sharedRevision != nil {
		return c.sharedRevision
	}
	return &c.revision
}

// A provisional Get may classify the span but cannot advance the shared
// cursor. Only the final, post-export publication commits these facts.
func (p *sourceProgress) acceptsHandleLocked(rev uint64, handle [sha256.Size]byte) bool {
	return rev > p.revision || rev != 0 && rev == p.revision && !p.withdrawn && (!p.hasHandle || p.handle == handle)
}

// A Get tells us the handle, not a specific watch status. ACTIVE and
// REFRESHING can both have an eligible lease. A watch tells us its status,
// not its handle. Merge only compatible facts at the same revision.
func (p *sourceProgress) observeLocked(rev uint64, status ReplacementStatus, handle *[sha256.Size]byte) bool {
	if rev == 0 || rev < p.revision {
		return false
	}
	if rev > p.revision {
		p.revision, p.status, p.hasHandle, p.withdrawn = rev, "", false, false
		p.handle = [sha256.Size]byte{}
	}
	if handle != nil {
		if p.withdrawn || p.hasHandle && p.handle != *handle {
			return false
		}
		p.handle, p.hasHandle = *handle, true
		return true
	}
	if status != StatusActive && status != StatusRefreshing {
		// A contradiction is not permission to keep serving material.
		p.withdrawn = true
		if p.hasHandle {
			return false
		}
	} else if p.withdrawn {
		return false
	}
	if p.status != "" && p.status != status {
		return false
	}
	p.status = status
	return true
}

// This receipt travels only with the caller-owned lease. Neither the cursor
// nor the client keeps handles or a history of revisions. An old, genuine
// rejection remains reportable, but editing its public handle or revision
// cannot turn it into a rejection of a different lease.
type leaseReceipt struct {
	revision uint64
	handle   [sha256.Size]byte
}

func (c *sourceCursor) rejectionKey(lease Lease, reason RejectionReason) (leaseReceipt, error) {
	if reason != TargetRejected || c == nil || lease.source != c || lease.Revision == 0 ||
		lease.Revision != lease.receipt.revision || len(lease.Handle) == 0 || len(lease.Handle) > cw.MaxHandleBytes ||
		sha256.Sum256(lease.Handle) != lease.receipt.handle {
		return leaseReceipt{}, classError(codes.InvalidArgument)
	}
	return lease.receipt, nil
}

type hostClient struct {
	conn       grpc.ClientConnInterface
	manager    *Manager
	clock      timeutil.Clock
	auth       credentials.PerRPCCredentials
	generation *bindGeneration    // Immutable identity of this callback client.
	refs       receiverRefs       // Shared by all installed attachments and issuer attempts on this bind.
	agreed     []protocol.Feature // Set before the client is published; none beyond the first release by default.
}

func newHostClient(
	conn grpc.ClientConnInterface, manager *Manager, clock timeutil.Clock, auth credentials.PerRPCCredentials,
	generation *bindGeneration,
) *hostClient {
	return &hostClient{conn: conn, manager: manager, clock: clock, auth: auth, generation: generation}
}

// sourceRequest is the request for one source call. The consumer's target is sent
// only to a host that negotiated credential.target.v1; any other host is never
// sent a field it cannot read, and the call proceeds as without a target.
func (h *hostClient) sourceRequest(c *sourceCursor) *pb.SourceRequest {
	r := c.request()
	if len(c.target) != 0 && slices.Contains(h.agreed, protocol.FeatureTarget) {
		r.Target = c.target
	}
	return r
}

// Use the actual subchannel's bind credential on every call, including
// subscription setup. The stock gRPC limits apply before our strict codec
// sees the reply (and to the actual bytes the transport sends).
func (h *hostClient) options(opts ...grpc.CallOption) []grpc.CallOption {
	return append(opts, grpc.PerRPCCredentials(h.auth), grpc.ForceCodecV2(encoding.GetCodecV2("proto")),
		grpc.MaxCallSendMsgSize(cw.MaxFrameBytes), grpc.MaxCallRecvMsgSize(cw.MaxFrameBytes))
}

func (h *hostClient) requestError(ctx context.Context, request proto.Message) error {
	if err := h.generation.check(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return ProviderError(err)
	}
	if h.auth == nil || !h.auth.RequireTransportSecurity() {
		return classError(codes.Unauthenticated)
	}
	if !admitFrame(request) {
		return classError(codes.InvalidArgument)
	}
	return nil
}

// Use only the original trailer from the very call that produced err. Never
// decode normalized status details, keep peer text or borrow another call's slots.
func credentialCallError(err error, trailer metadata.MD, slots []*pb.Slot) error {
	if err == nil {
		return nil
	}
	if f, admitted := rp.CredentialFailureFromError(err, trailer); admitted {
		return admittedFailure(f, slots)
	}
	return ProviderError(err)
}

type callbackReply interface {
	proto.Message
	GetVersion() uint32
}

func (h *hostClient) invoke(
	ctx context.Context, method string, in proto.Message, out callbackReply, slots []*pb.Slot,
) error {
	if err := h.requestError(ctx, in); err != nil {
		return err
	}
	envelope := rp.NewTransportEnvelope(out, false)
	var trailer metadata.MD
	if err := h.conn.Invoke(ctx, method, in, envelope, h.options(grpc.Trailer(&trailer))...); err != nil {
		return credentialCallError(err, trailer, slots)
	}
	if envelope.AdmissionError() != nil || out.GetVersion() != contract.CredentialWire {
		return classError(codes.DataLoss)
	}
	return ProviderError(ctx.Err())
}

// Release short-lived RPC state before telemetry. Check the original caller
// and installation independently of the per-call child canceled by release.
type callbackHandoff struct {
	release    context.CancelFunc
	generation *bindGeneration
	// Capture Done outside all locks. Resolve the exact cancellation class
	// outside them too: the original caller may implement context.Context.
	ends    [4]<-chan struct{}
	shorter <-chan struct{} // Shortened middleware authority on an issuer's primary RPC.
	cause   func() error
}

func (d callbackHandoff) settle() {
	if d.release != nil {
		d.release()
	}
}

func (d callbackHandoff) check(err error) error {
	return d.publish(nil, nil, func() error { return err })
}

// Publication order: progress (if any), bind generation, then reference index
// (Get only). Attach holds registry, generation, then index; issuer entry takes
// only the index. No path from these locks takes progress or the registry.
// Only SDK-owned checks and the local result commit run here, never RPCs,
// telemetry, author contexts or callbacks. Cancellation is irreversible.
func (d callbackHandoff) publish(p *sourceProgress, lease *leasePublication, commit func() error) error {
	if p != nil {
		p.mu.Lock()
	}
	interrupted, err := d.commitGeneration(lease, commit)
	if p != nil {
		p.mu.Unlock()
	}
	if interrupted {
		return d.cause()
	}
	return err
}

func (d callbackHandoff) commitGeneration(lease *leasePublication, commit func() error) (bool, error) {
	g := d.generation
	if g == nil {
		return false, classError(codes.Unauthenticated)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	var refused error
	if lease != nil {
		lease.host.refs.mu.RLock()
		defer lease.host.refs.mu.RUnlock()
		if !lease.host.refs.permitsLocked(lease.keys) {
			refused = classError(codes.DataLoss)
		}
	}
	if !g.liveLocked() {
		return false, classError(codes.Unauthenticated)
	}
	// Sample expiry after all lock acquisitions, including gRPC's connection
	// state check. Only nonblocking end signals and local cursor data follow.
	if lease != nil && !lease.expires.IsZero() && !lease.expires.After(lease.host.clock.Now()) {
		refused = ErrLeaseExpired
	}
	select {
	case <-d.ends[0]:
	case <-d.ends[1]:
	case <-d.ends[2]:
	case <-d.ends[3]:
	case <-d.shorter:
	default:
		if refused != nil {
			return false, refused
		}
		return false, commit()
	}
	return true, nil
}

type leasePublication struct {
	host    *hostClient
	keys    [][sha256.Size]byte
	expires time.Time
}

func (h *hostClient) unary(
	ctx context.Context, method string, in proto.Message, out callbackReply, slots []*pb.Slot, d callbackHandoff,
	accept func() error,
) error {
	traced, span := startClientTrace(ctx, method)
	g := h.generation
	err := g.check()
	if err == nil {
		call, cancel := followRetirement(traced, g.lifetime)
		err = h.invoke(call, method, in, out, slots)
		if err == nil && accept != nil {
			err = accept()
		}
		cancel()
		if interrupted := ctx.Err(); interrupted != nil {
			err = ProviderError(interrupted)
		}
	}
	d.settle()
	err = d.check(err)
	finishCredentialSpan(span, err)
	// The individual caller publishes after export, with its own result facts.
	if err != nil {
		wipeProtectedMessage(out)
	}
	return err
}

func callbackDeliveryError(ctx context.Context, g *bindGeneration, result error) error {
	cause := ctx.Err()
	if fence := g.check(); fence != nil {
		return fence
	}
	if cause != nil {
		return ProviderError(cause)
	}
	return result
}

// Settle the actual call before handing a lease to the source or issuer.
// Its original lifetime, not the canceled per-RPC child, fences the result.
func (h *hostClient) getLease(
	ctx context.Context, c *sourceCursor, d callbackHandoff,
) (Lease, error) {
	var reply pb.LeaseReply
	var lease Lease
	var keys leaseHandleKeys
	p := c.progress()
	candidate := leasePublication{host: h}
	request := h.sourceRequest(c)
	err := h.unary(ctx, pb.CredentialHost_Get_FullMethodName, request, &reply, []*pb.Slot{c.slot}, d, func() error {
		var err error
		lease, err = h.acceptLease(c, &reply, h.clock.Now(), &keys)
		if err != nil {
			return err
		}
		candidate.keys = keys[:1+len(lease.ParentLeases)]
		candidate.expires, _ = lease.Expiry.ExpiresAt()
		return d.publish(p, &candidate, func() error {
			if !p.acceptsHandleLocked(lease.Revision, keys[0]) {
				return classError(codes.DataLoss)
			}
			return nil
		})
	})
	if err != nil {
		err = d.check(err)
	} else {
		err = d.publish(p, &candidate, func() error {
			if !p.observeLocked(lease.Revision, "", &keys[0]) {
				return classError(codes.DataLoss)
			}
			return nil
		})
	}
	if err != nil {
		// readLease may already have transferred the detached reply's bytes.
		lease.Wipe()
	}
	return lease, err
}

func (h *hostClient) acceptLease(
	c *sourceCursor, reply *pb.LeaseReply, received time.Time, keys *leaseHandleKeys,
) (Lease, error) {
	lease, err := readLease(reply)
	if err != nil {
		return Lease{}, classError(codes.DataLoss)
	}
	if err = h.manager.sourceLeaseError(c.slot, lease, received); err != nil {
		lease.Wipe()
		return Lease{}, err
	}
	if !keys.compile(lease.Handle, lease.ParentLeases) {
		lease.Wipe()
		return Lease{}, classError(codes.DataLoss)
	}
	handles := keys[:1+len(lease.ParentLeases)]
	if slices.Contains(handles, sha256.Sum256(c.ref)) {
		lease.Wipe()
		return Lease{}, classError(codes.DataLoss)
	}
	lease.source = c
	lease.receipt = leaseReceipt{revision: lease.Revision, handle: keys[0]}
	return lease, nil
}

// Check the authorized projection before the host emits material and again at
// the consumer's receipt. Foreign exact types have no local schema; the host
// must validate those against its catalog. Do not guess a subtype projection.
func (m *Manager) acceptsSourceMaterial(slot *pb.Slot, typ string, material Material) bool {
	if !slices.Contains(slot.GetAccepts(), typ) {
		return false
	}
	known := m.schemas[typ] != nil || !cw.ValidDeclaredTypeID(typ)
	return !known || m.checkMaterial(typ, material) == nil
}

func (m *Manager) acceptsSourceLease(slot *pb.Slot, lease Lease, now time.Time) bool {
	return m.sourceLeaseError(slot, lease, now) == nil
}

func (m *Manager) sourceLeaseError(slot *pb.Slot, lease Lease, now time.Time) error {
	if !m.acceptsSourceMaterial(slot, lease.Type, lease.Material) {
		return classError(codes.DataLoss)
	}
	at, finite := lease.Expiry.ExpiresAt()
	if finite && !at.After(now) {
		return ErrLeaseExpired
	}
	if lease.MaxTTL != 0 && (!finite || at.After(now.Add(lease.MaxTTL))) {
		return classError(codes.DataLoss)
	}
	return nil
}

func (h *hostClient) reportRejection(
	ctx context.Context, c *sourceCursor, handle []byte, revision uint64, reason RejectionReason, d callbackHandoff,
) error {
	in := &pb.Rejection{Version: contract.CredentialWire, SourceRef: c.ref, LeaseHandle: handle,
		Revision: revision, Reason: string(reason)}
	err := h.unary(ctx, pb.CredentialHost_Invalidate_FullMethodName, in, &pb.Version{}, []*pb.Slot{c.slot}, d, nil)
	return d.check(err)
}

func (h *hostClient) sendPrompt(
	ctx context.Context, id string, p Prompt, inputs []*pb.Slot, d callbackHandoff,
) (PromptDisposition, error) {
	var reply pb.PromptReply
	var disposition PromptDisposition
	err := h.unary(ctx, pb.CredentialHost_Prompt_FullMethodName, promptFrame(id, p), &reply, inputs, d, func() error {
		disposition = PromptDisposition(reply.GetDisposition())
		switch disposition {
		case PromptPresented:
			return nil
		case PromptDenied:
			return classError(codes.PermissionDenied)
		case PromptCancelled:
			return classError(codes.Canceled)
		default:
			disposition = ""
			return classError(codes.DataLoss)
		}
	})
	if fence := d.check(nil); fence != nil {
		return "", fence
	}
	return disposition, err
}

func (h *hostClient) openWatch(
	ctx context.Context, c *sourceCursor, d callbackHandoff,
) (ReplacementStream, error) {
	call, span := startClientTrace(withoutSourceDeadline{ctx}, pb.CredentialHost_Watch_FullMethodName)
	req := h.sourceRequest(c)
	fail := func(err error) (ReplacementStream, error) {
		d.settle()
		err = d.check(err)
		finishCredentialSpan(span, err)
		return nil, d.check(err)
	}
	if err := h.requestError(call, req); err != nil {
		return fail(err)
	}
	g := h.generation
	call, cancel := followRetirement(call, g.lifetime)
	stream, err := pb.NewCredentialHostClient(h.conn).Watch(call, req, h.options()...)
	err = d.check(err)
	if err != nil {
		cancel()
		err = credentialCallError(err, nil, []*pb.Slot{c.slot}) // No stream or original trailer on setup failure.
		return fail(err)
	}
	w := &hostWatch{stream: stream, cursor: c, delivery: d, ctx: call, cancel: cancel, span: span}
	// Cancellation retires even an idle subscription with no pending Recv.
	// The callback does not read stop, including when ctx is already canceled.
	w.stop = context.AfterFunc(call, func() { w.end(w.deliveryError(ProviderError(call.Err())), nil) })
	if fence := d.check(nil); fence != nil {
		return nil, w.finish(fence)
	}
	return w, nil
}

type hostWatch struct {
	protectedRendering
	stream   grpc.ClientStream
	cursor   *sourceCursor
	delivery callbackHandoff
	ctx      context.Context
	cancel   context.CancelFunc
	span     trace.Span
	stop     func() bool

	// ReplacementStream has one reader; Close and cancellation may race it.
	last   uint64
	once   sync.Once
	closed atomic.Bool // Explicit Close can race an already-admitted actionable terminal.
	err    error       // Published by once; read only after once.Do returns.
}

func isHostStreamEOF(err error) bool {
	return err == io.EOF //nolint:errorlint // Only the concrete transport sentinel means clean completion.
}

func (w *hostWatch) end(err error, stop func() bool) {
	won := false
	w.once.Do(func() {
		if stop != nil {
			stop()
		}
		w.err = err
		w.cancel()
		w.delivery.settle()
		won = true
	})
	if won {
		// A synchronous exporter may Close this stream or join its cleanup.
		// The terminal result and all cancellation links are settled first.
		err = w.deliveryError(err)
		if isHostStreamEOF(err) {
			err = nil
		}
		finishCredentialSpan(w.span, err)
	}
}

func (w *hostWatch) deliveryError(err error) error {
	return w.publish(nil, func() error { return err })
}

func (w *hostWatch) publish(p *sourceProgress, commit func() error) error {
	return w.delivery.publish(p, nil, func() error {
		if w.closed.Load() {
			return classError(codes.Canceled)
		}
		return commit()
	})
}

func (w *hostWatch) finish(err error) error {
	w.end(w.deliveryError(err), w.stop)
	// Our own cleanup must not erase an admitted terminal class. Actual
	// retirement, caller cancellation or Close still withholds stale detail.
	return w.deliveryError(w.err)
}

func (w *hostWatch) Close() error {
	w.closed.Store(true)
	w.end(classError(codes.Canceled), w.stop)
	return nil
}

func (w *hostWatch) Recv() (Replacement, error) {
	if fence := w.deliveryError(nil); fence != nil {
		return Replacement{}, w.finish(fence)
	}
	if err := w.ctx.Err(); err != nil {
		return Replacement{}, w.finish(ProviderError(err))
	}
	var item pb.Replacement
	envelope := rp.NewTransportEnvelope(&item, false)
	for {
		if err := w.stream.RecvMsg(envelope); err != nil {
			if !isHostStreamEOF(err) {
				err = credentialCallError(err, w.stream.Trailer(), []*pb.Slot{w.cursor.slot})
			} else if w.last == 0 { // The peer cannot omit its initial snapshot.
				err = classError(codes.DataLoss)
			}
			return Replacement{}, w.finish(err)
		}
		if err := w.ctx.Err(); err != nil {
			return Replacement{}, w.finish(ProviderError(err))
		}
		if envelope.AdmissionError() != nil || item.GetVersion() != contract.CredentialWire {
			return Replacement{}, w.finish(classError(codes.DataLoss))
		}
		next := Replacement{Revision: item.GetRevision(), Status: ReplacementStatus(item.GetStatus())}
		current, err := w.observe(next)
		if err != nil {
			return Replacement{}, w.finish(err)
		}
		if current {
			return next, nil
		}
	}
}

func (w *hostWatch) observe(next Replacement) (bool, error) {
	p := w.cursor.progress()
	current := false
	err := w.publish(p, func() error {
		if next.Revision <= w.last {
			return classError(codes.DataLoss)
		}
		w.last = next.Revision
		if next.Revision < p.revision {
			return nil // Ordered on this stream, but already superseded by a Get or another Watch.
		}
		if !p.observeLocked(next.Revision, next.Status, nil) {
			return classError(codes.DataLoss)
		}
		current = true
		return nil
	})
	return current, err
}
