package credential

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"time"

	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// Source is a live credential slot of one native client generation. Keep the
// source, not a cached lease. Replacement of its binding or retirement of its
// generation permanently disables it. Methods are safe for concurrent use.
// The SDK retains the scoped reference and non-material revision, status and
// lease identity facts, never a second material snapshot.
type Source interface {
	// Get retrieves the current authorized lease from the host. Concurrent
	// calls are independent; the host owns caching and refresh coalescing.
	// The caller owns the lease bytes and should Wipe them after their last use.
	// A finite lease that expires before delivery returns ErrLeaseExpired.
	Get(context.Context) (Lease, error)
	// Invalidate reports the exact lease this source delivered and the closed
	// reason the target rejected it. Identical in-flight reports share one RPC.
	// The first caller's deadline bounds the shared RPC. Each caller can stop
	// waiting independently; the last departure cancels the RPC.
	Invalidate(context.Context, Lease, RejectionReason) error
	// Watch subscribes to material-free revisions, starting with current status.
	// Recv skips ordered notifications overtaken by a Get or another Watch.
	// A duplicate or decreasing stream revision, or contradictory facts at the
	// same current revision, end the stream with DataLoss. Watch never sends
	// a deadline to its host. Caller cancellation, deadline or retirement still
	// end it locally. A successful acquisition sheds its temporary deadline.
	// A call which races the host's revocation or rebinding of the source ends
	// with ErrSourceRetired or a gRPC PermissionDenied status: a Recv parked on
	// the stream, and a Get, Invalidate or Watch begun before the plugin applied
	// the change (a Watch reports it at its first Recv). Loss of the bind is
	// Unauthenticated. See SourceError. Each means the source is gone: do not
	// subscribe again on it.
	Watch(context.Context) (ReplacementStream, error)
}

// SourceError classifies a local source lookup or lifetime failure. It carries
// no rejected name, reference, peer text or material. Match with errors.Is.
//
// A source can permanently lose its authority in two ways, and the caller sees
// a different error for each. Removal of its profile or a rebind retires the
// generation and the host revokes the source's reference. A call begun after
// the plugin applied that change, and an open HTTP response, fail with
// ErrSourceRetired. A call which races the change can end differently: a Recv
// parked on an open Watch, and a Get, Invalidate or the first Recv of a Watch
// begun before the plugin applied it, can fail with a gRPC PermissionDenied
// status instead. The host's revocation of the reference and the plugin's
// retirement of the generation reach the call separately, a caller cannot know
// which came first, and PermissionDenied is the more common outcome for a
// parked Recv. A caller which matches only ErrSourceRetired misses that case:
// check status.Code as well.
// Loss of the authenticated bind itself (the host retiring the pair, or either
// original transport ending) is never ErrSourceRetired: every such call, parked
// or started afterwards, fails with a gRPC Unauthenticated status, which
// errors.Is does not match to this type; use status.Code. Each of these means
// the source is gone. None is retryable on the same source, and a caller must
// not subscribe again on it: take a new Source from SourceFor in the next generation.
type SourceError uint8

const (
	// ErrNoSourceContext means SourceFor was called outside a credential-enabled generation.
	ErrNoSourceContext SourceError = iota + 1
	// ErrUnknownSlot means the name is not a declared consumer slot or issuer input.
	ErrUnknownSlot
	// ErrSourceRetired means this source's generation was retired by removal of its profile or a
	// rebind. A call which raced that change, or a Recv parked on the host at that moment, can
	// instead end with a gRPC PermissionDenied status, and loss of the authenticated bind is
	// reported as Unauthenticated: see SourceError.
	ErrSourceRetired
	// ErrLeaseExpired means a finite lease reached its expiry before local delivery.
	ErrLeaseExpired
	// ErrInvalidTarget means a target is not one the peers admit: the claims given to WithTarget, or the
	// value given to Origin. At most 32 claims, none repeated, each a [ClaimOrigin] claim in canonical form.
	ErrInvalidTarget
)

// Error returns a fixed diagnostic.
func (e SourceError) Error() string {
	switch e {
	case ErrNoSourceContext:
		return "credential source context unavailable"
	case ErrUnknownSlot:
		return "undeclared credential slot"
	case ErrSourceRetired:
		return "credential source retired"
	case ErrLeaseExpired:
		return "credential lease expired"
	case ErrInvalidTarget:
		return "invalid credential source target"
	default:
		return "invalid credential source error"
	}
}

// GRPCStatus reports a class only, never an actionable instruction about a different slot.
func (e SourceError) GRPCStatus() *status.Status {
	switch e {
	case ErrUnknownSlot, ErrInvalidTarget:
		return status.New(codes.InvalidArgument, "")
	case ErrNoSourceContext, ErrSourceRetired:
		return status.New(codes.FailedPrecondition, "")
	case ErrLeaseExpired:
		return status.New(codes.DataLoss, "")
	default:
		return status.New(codes.Internal, "")
	}
}

type generationSourcesKey struct{}

type generationSources struct {
	acquisition acquisitionLifetime
	retirement  rpcLifetime
	set         *attachedSources
	slots       []*pb.Slot
	live        []liveSource
}

// SourceOption adjusts the Source that SourceFor returns.
type SourceOption func(*sourceOptions)

type sourceOptions struct{ target []Claim }

// WithTarget reports where the consumer will send the credential the Source
// returns, as [ClaimOrigin] claims built with [Origin]. The Source sends them with
// every Get and Watch, so the host can compare them with the target it authorized
// for this binding. They are the plugin's own statement, not proof; the host
// decides what a mismatch means. They are public: never put a secret in a claim.
// They go only to a host which negotiated credential.target.v1: any other host
// receives nothing and the Source behaves as without them. For a slot which has
// a binding, SourceFor returns ErrInvalidTarget for claims the peers do not
// admit: more than 32, a repeated claim, another kind, or a value which is not a
// canonical origin. A slot with no binding fails first, with ErrCredentialRequired.
// Several WithTarget options add their claims together.
// With this option the Source is distinct from the slot's plain Source: it takes
// back only the leases it delivered and shares no in-flight rejection with it,
// while both observe the same revisions.
func WithTarget(claims ...Claim) SourceOption {
	return func(o *sourceOptions) { o.target = append(o.target, claims...) }
}

// SourceFor returns the named slot snapshotted for CreateClient and OnStart.
// A declared but unattached slot returns ErrCredentialRequired with its name;
// discovery, ordinary RPC contexts and undeclared names cannot select a source.
func SourceFor(ctx context.Context, slot string, opts ...SourceOption) (Source, error) {
	if ctx == nil {
		return nil, ErrNoSourceContext
	}
	g, ok := ctx.Value(generationSourcesKey{}).(*generationSources)
	if !ok || g == nil {
		return nil, ErrNoSourceContext
	}
	var live *liveSource
	for i := range g.live {
		if g.live[i].cursor.slot.GetName() == slot {
			live = &g.live[i]
			break
		}
	}
	if err := g.interrupted(ctx); err != nil {
		return nil, err
	}
	if live != nil {
		var o sourceOptions
		for _, opt := range opts {
			if opt != nil {
				opt(&o)
			}
		}
		if len(o.target) == 0 {
			return live, nil
		}
		return live.reporting(o.target)
	}
	declared := declaredSourceSlot(g.slots, slot)
	if declared == nil {
		return nil, ErrUnknownSlot
	}
	return nil, &FailureError{Kind: ErrCredentialRequired, Slot: declared.GetName()}
}

// reporting is a Source of the same slot, generation and observed revisions that
// sends the consumer's target with every call to the host.
func (s *liveSource) reporting(claims []Claim) (Source, error) {
	if !admitsTarget(claims) {
		return nil, ErrInvalidTarget
	}
	return &liveSource{generation: s.generation, cursor: sourceCursor{
		slot: s.cursor.slot, ref: s.cursor.ref, target: convertList(claims, toClaim),
		sharedRevision: s.cursor.sharedRevision,
	}}, nil
}

// A native acquisition removes its deadline on success. Its creator's earlier
// deadline also stops applying at that point; neither bounds a later Get.
type acquisitionLifetime struct {
	rpcLifetime
	startDeadline time.Time
}

func (a acquisitionLifetime) Deadline() (time.Time, bool) {
	d, ok := a.parent.Deadline()
	if ok && !a.startDeadline.IsZero() && a.startDeadline.Before(d) {
		return a.startDeadline, true
	}
	return d, ok
}

func (g *generationSources) interrupted(caller context.Context) error {
	var err error
	if caller == nil {
		err = classError(codes.InvalidArgument)
	} else {
		err = ProviderError(caller.Err())
	}
	if g.retirement.Err() != nil || g.set != nil && g.set.ctx.Err() != nil {
		err = ErrSourceRetired
	} else {
		switch cause := g.acquisition.Err(); {
		case errors.Is(cause, context.DeadlineExceeded):
			err = context.DeadlineExceeded
		case errors.Is(cause, context.Canceled):
			err = ErrSourceRetired
		}
	}
	if g.set != nil {
		if fence := g.set.client.generation.check(); fence != nil {
			return fence
		}
	}
	return err
}

// No application values or cancellation causes cross into a credential call.
// Only the caller supplies trace identity. A caller cannot extend the SDK's
// operation or generation lifetime by supplying Background or WithoutCancel.
func joinSourceCall(caller, lifetime context.Context) (context.Context, context.CancelFunc) {
	parent := linkedLifetime(caller)
	var call context.Context
	var cancel context.CancelFunc
	deadline, limited := lifetime.Deadline()
	callerDeadline, callerLimited := parent.Deadline()
	if limited && (!callerLimited || !callerDeadline.Before(deadline)) {
		call, cancel = context.WithDeadline(parent, deadline)
	} else {
		call, cancel = context.WithCancel(parent)
	}
	if done := lifetime.Done(); done == nil || done == caller.Done() {
		return call, cancel // The caller already supplies this cancellation.
	}
	stop := context.AfterFunc(lifetime, cancel)
	if lifetime.Err() != nil {
		cancel()
	}
	return call, func() { stop(); cancel() }
}

// Keep the caller's Done and Err but never encode a grpc-timeout for Watch.
type withoutSourceDeadline struct{ context.Context }

func (withoutSourceDeadline) Deadline() (time.Time, bool) { return time.Time{}, false }

func (g *generationSources) call(caller context.Context, watch bool) (context.Context, context.CancelFunc) {
	var call context.Context
	var cancel context.CancelFunc
	if watch {
		// Link cancellation, not a copy of the acquisition's temporary timer.
		// The callback transport suppresses the wire deadline for every Watch.
		call, cancel = followRetirement(linkedLifetime(caller), g.acquisition)
	} else {
		call, cancel = joinSourceCall(caller, g.acquisition)
	}
	stop := context.AfterFunc(g.set.ctx, cancel)
	if g.set.ctx.Err() != nil {
		cancel()
	}
	return call, func() { stop(); cancel() }
}

type liveSource struct {
	protectedRendering
	generation *generationSources
	cursor     sourceCursor
	mu         sync.Mutex
	rejections map[leaseReceipt]*inflightRejection
}

func (g *generationSources) handoff(caller context.Context, release context.CancelFunc) callbackHandoff {
	return callbackHandoff{
		release: release, generation: g.set.client.generation,
		ends:  [4]<-chan struct{}{caller.Done(), g.acquisition.Done(), g.retirement.Done(), g.set.ctx.Done()},
		cause: func() error { return g.interrupted(caller) },
	}
}

func (s *liveSource) Get(ctx context.Context) (Lease, error) {
	g := s.generation
	if err := g.interrupted(ctx); err != nil {
		return Lease{}, err
	}
	call, done := g.call(ctx, false)
	return g.set.client.getLease(call, &s.cursor, g.handoff(ctx, done))
}

type inflightRejection struct {
	done     chan struct{}
	released chan struct{} // Allocated only for callers waiting for an abandoned transport.
	cancel   context.CancelFunc
	waiters  int // Protected by liveSource.mu.
	err      error
}

// A shared rejection is owned by its waiters, not by the first caller's
// cancellation. Keep its deadline and trace link; the last waiter cancels it.
func (s *liveSource) reserveRejection(
	ctx context.Context, key leaseReceipt,
) (*inflightRejection, context.Context, error) {
	g := s.generation
	deadline, limited := ctx.Deadline() // Do not consult a caller's context under the source lock.
	var shared context.Context
	var pending *inflightRejection
	for {
		s.mu.Lock()
		pending = s.rejections[key]
		if pending == nil || pending.waiters != 0 {
			break
		}
		// The last waiter canceled this RPC. Never join its abandoned
		// outcome or start a duplicate while its transport is returning.
		if pending.released == nil {
			pending.released = make(chan struct{})
		}
		released := pending.released
		s.mu.Unlock()
		select {
		case <-released:
		case <-ctx.Done():
		case <-g.acquisition.Done():
		case <-g.retirement.Done():
		case <-g.set.ctx.Done():
		case <-g.set.client.generation.lifetime.Done():
		}
		if err := g.handoff(ctx, nil).check(nil); err != nil {
			return nil, nil, err
		}
	}
	if pending == nil {
		if s.rejections == nil {
			s.rejections = make(map[leaseReceipt]*inflightRejection)
		}
		pending = &inflightRejection{done: make(chan struct{})}
		if limited {
			shared, pending.cancel = context.WithDeadline(context.Background(), deadline)
		} else {
			shared, pending.cancel = context.WithCancel(context.Background())
		}
		s.rejections[key] = pending
	}
	pending.waiters++
	s.mu.Unlock()
	return pending, shared, nil
}

func (s *liveSource) Invalidate(ctx context.Context, lease Lease, reason RejectionReason) error {
	g := s.generation
	if err := g.interrupted(ctx); err != nil {
		return err
	}
	key, err := s.cursor.rejectionKey(lease, reason)
	if err != nil {
		return err
	}
	pending, shared, err := s.reserveRejection(ctx, key)
	if err != nil {
		return err
	}

	if shared != nil {
		// The transport owns only the handle it must send. A waiter can
		// return and wipe its entire lease while another still needs the RPC.
		handle := bytes.Clone(lease.Handle)
		if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
			shared = trace.ContextWithSpanContext(shared, sc.WithTraceState(trace.TraceState{}))
		}
		//nolint:gosec // G118: the last waiter or generation retirement cancels shared work, not the first caller.
		go s.sendRejection(shared, pending, key, handle, reason)
	}
	select {
	case <-pending.done:
		err = pending.err
	case <-ctx.Done():
	case <-g.acquisition.Done():
	case <-g.retirement.Done():
	case <-g.set.client.generation.lifetime.Done():
	case <-g.set.ctx.Done():
	}
	s.mu.Lock()
	pending.waiters--
	abandoned := pending.waiters == 0 && s.rejections[key] == pending
	s.mu.Unlock()
	if abandoned {
		pending.cancel()
	}
	return g.handoff(ctx, nil).check(err)
}

func (s *liveSource) sendRejection(
	ctx context.Context, pending *inflightRejection, key leaseReceipt, handle []byte, reason RejectionReason,
) {
	g := s.generation
	call, done := g.call(ctx, false)
	release := func() {
		s.mu.Lock()
		if s.rejections[key] == pending {
			delete(s.rejections, key)
		}
		if pending.released != nil {
			close(pending.released)
		}
		s.mu.Unlock()
		clear(handle)
		done()
		pending.cancel()
	}
	// Each waiter checks its actual caller at delivery. Our private worker
	// context bounds the RPC but was canceled by release before telemetry.
	d := g.handoff(context.Background(), release)
	err := g.set.client.reportRejection(call, &s.cursor, handle, key.revision, reason, d)
	pending.err = err
	close(pending.done)
}

func (s *liveSource) Watch(ctx context.Context) (ReplacementStream, error) {
	g := s.generation
	if err := g.interrupted(ctx); err != nil {
		return nil, err
	}
	call, done := g.call(ctx, true)
	return g.set.client.openWatch(call, &s.cursor, g.handoff(ctx, done))
}
