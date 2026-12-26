package plugin

import (
	"context"
	"errors"
	"sync"
	"time"

	"google.golang.org/grpc"

	"github.com/omniviewdev/plugin-sdk/internal/actionoutcome"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// defaultActionDeadline is how long an action may run when its descriptor
// declares no deadlineSeconds.
const defaultActionDeadline = 600 * time.Second

// The sentences the SDK itself puts on a cancelled or timed-out action. They are
// fixed public text: nothing the provider returned reaches them.
const (
	actionCancelledMessage = "The action was cancelled."
	actionDeadlineMessage  = "The action did not finish within its deadline."
	timeoutCode            = "TIMEOUT"
)

// The causes of an operation's context, which tell the cancellation the host asked
// for and the deadline apart from any other end of the call.
var (
	// errCancelRequested ends an operation that CancelAction named.
	errCancelRequested = actionoutcome.ErrStopRequested
	// errDeadline ends an operation that ran past the deadline of its descriptor.
	errDeadline = errors.New("action deadline exceeded")
)

// operationRegistry holds the actions a server runs under an operation ID, so that
// CancelAction can end them. The zero value is ready to use.
type operationRegistry struct {
	mu      sync.Mutex
	running map[string]context.CancelCauseFunc
}

// register records a running action under id and returns the release that removes
// it; the release may be called more than once and never removes the registration
// of a later action under the same ID. A second registration of a live ID is
// INVALID_REQUEST: the ID is the host's task ID, and with two runs of it one cancel
// would stop the other.
func (r *operationRegistry) register(id string, cancel context.CancelCauseFunc) (release func(), err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, live := r.running[id]; live {
		return nil, invalid("operation id is already running")
	}
	if r.running == nil {
		r.running = make(map[string]context.CancelCauseFunc)
	}
	r.running[id] = cancel
	return sync.OnceFunc(func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.running, id)
	}), nil
}

// cancel ends the action running under id with errCancelRequested and reports
// whether one was running. The cancel runs under the lock, so a release that
// follows it, and the cause read that follows the release, always see it.
func (r *operationRegistry) cancel(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	cancel, running := r.running[id]
	if running {
		cancel(errCancelRequested)
	}
	return running
}

// operation is one running action: the context its producer runs under, which
// ends with the call's own context, at the deadline of the action's descriptor
// and, when the action has an operation ID, when CancelAction names it.
type operation struct {
	// ctx is the producer's context.
	ctx     context.Context //nolint:containedctx // The context is the operation's product, handed to its producer.
	release func()
	cancel  context.CancelCauseFunc
	stop    context.CancelFunc

	once  sync.Once
	cause error
}

// start begins an operation under parent. It fails with INVALID_REQUEST while
// another operation runs under id. The caller ends it with end, when the producer
// returns.
func (r *operationRegistry) start(
	parent context.Context,
	id string,
	descriptor *sdkaction.Descriptor,
) (*operation, error) {
	ctx, cancel := context.WithCancelCause(parent)
	ctx, stop := context.WithDeadlineCause(ctx, time.Now().Add(actionDeadline(descriptor)), errDeadline)
	o := &operation{ctx: ctx, release: func() {}, cancel: cancel, stop: stop}
	if id != "" {
		release, err := r.register(id, cancel)
		if err != nil {
			stop()
			cancel(nil)
			return nil, err
		}
		o.release = release
	}
	return o, nil
}

// end releases the operation's ID, so that a CancelAction after it finds nothing,
// and then reads why the producer's context ended: errCancelRequested, errDeadline,
// any other cause, or nil while the context is live. It reads the cause once, when
// the producer returns, and a later call answers that same cause: no later
// cancellation can change the outcome of a producer that already returned.
func (o *operation) end() error {
	o.once.Do(func() {
		o.release()
		o.cause = context.Cause(o.ctx)
		o.stop()
		o.cancel(nil)
	})
	return o.cause
}

// actionDeadline is how long the action of descriptor may run: its deadlineSeconds,
// else 600 s. descriptor is nil when the provider does not describe its actions.
func actionDeadline(descriptor *sdkaction.Descriptor) time.Duration {
	if descriptor == nil || descriptor.DeadlineSeconds == 0 {
		return defaultActionDeadline
	}
	return time.Duration(descriptor.DeadlineSeconds) * time.Second
}

// finiteActionFailure is the error a finite action answers when it returned err
// and its context ended because the host cancelled it or its deadline passed: the
// class and the SDK's own sentence, in place of what the provider returned, which is
// only a consequence. Any other error is the provider's, and so is a result.
func finiteActionFailure(cause, err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(cause, errCancelRequested):
		return resourcev2.NewError("CANCELLED", actionCancelledMessage)
	case errors.Is(cause, errDeadline):
		return resourcev2.NewError(timeoutCode, actionDeadlineMessage)
	}
	return err
}

// cancelActionHandler serves CancelAction through the same strict envelope as the
// ancillary call, so that raw-wire admission failures keep their class.
//
//nolint:revive // gRPC requires the server argument before the request context.
func cancelActionHandler(
	srv any,
	ctx context.Context,
	dec func(any) error,
	i grpc.UnaryServerInterceptor,
) (any, error) {
	r := &resourcepb.CancelActionRequest{}
	e := &envelope{message: r}
	if err := dec(e); err != nil {
		return nil, rpcError(invalid("malformed cancel action request"))
	}
	if e.err != nil {
		return nil, rpcError(e.err)
	}
	f := func(ctx context.Context, v any) (any, error) {
		s, ok := srv.(*ancillaryServer)
		if !ok {
			return nil, rpcError(invalid("invalid ancillary server"))
		}
		request, ok := v.(*resourcepb.CancelActionRequest)
		if !ok {
			return nil, rpcError(invalid("invalid cancel action request"))
		}
		out, err := s.cancelAction(ctx, request)
		if err != nil {
			return nil, rpcErrorContext(ctx, "cancel_action", s.owner.classify(err))
		}
		return out, nil
	}
	if i == nil {
		return f(ctx, r)
	}
	return i(
		ctx,
		r,
		&grpc.UnaryServerInfo{Server: srv, FullMethod: resourcepb.ResourceAncillary_CancelAction_FullMethodName},
		f,
	)
}

// cancelAction ends the action running under the request's operation ID, on either
// lane. An ID that is not running is not an error: the action has not registered yet,
// or it has returned and its outcome is on its way.
func (s *ancillaryServer) cancelAction(
	ctx context.Context,
	r *resourcepb.CancelActionRequest,
) (*resourcepb.CancelActionResponse, error) {
	if r.GetVersion() != contract.ResourceWire {
		return nil, unsupported("unsupported cancel action wire version")
	}
	if _, err := incomingSession(ctx, s.owner.settings); err != nil {
		return nil, err
	}
	if err := resourcev2.ValidateOperationID(r.OperationId); err != nil {
		return nil, err
	}
	return &resourcepb.CancelActionResponse{
		Version: contract.ResourceWire,
		Found:   s.owner.operations.cancel(r.OperationId),
	}, nil
}
