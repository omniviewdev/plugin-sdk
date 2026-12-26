package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	grpcodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/internal/actionoutcome"
	"github.com/omniviewdev/plugin-sdk/internal/obs"
	"github.com/omniviewdev/plugin-sdk/internal/traceprop"
	logging "github.com/omniviewdev/plugin-sdk/log"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

func streamContext(stream grpc.ServerStream, s *ancillaryServer) (context.Context, error) {
	return incomingSession(stream.Context(), s.owner.settings)
}

func watchConnectionsHandler(srv any, stream grpc.ServerStream) error {
	s, ok := srv.(*ancillaryServer)
	if !ok {
		return rpcError(invalid("invalid ancillary server"))
	}
	r := &resourcepb.AncillaryRequest{}
	e := &envelope{message: r}
	if err := stream.RecvMsg(e); err != nil {
		return rpcError(invalid("malformed connection stream request"))
	}
	if e.err != nil {
		return rpcError(e.err)
	}
	if r.GetVersion() != contract.ResourceWire {
		return rpcError(unsupported("unsupported stream wire version"))
	}
	if r.Operation != "watchConnections" {
		return rpcError(invalid("unexpected connection stream operation"))
	}
	base, err := streamContext(stream, s)
	if err != nil {
		return rpcError(err)
	}
	p, ok := s.owner.impl.(resourcev2.ConnectionBrowser)
	if !ok {
		return rpcError(unsupported("connection browser unsupported"))
	}
	ctx, cancel := context.WithCancel(base)
	events := make(chan []types.Connection, 1)
	done := make(chan error, 1)
	go func() { done <- p.WatchConnections(ctx, events) }()

	send := func(v []types.Connection) error {
		out, sendErr := connectionPresentationJSON(base, v)
		if sendErr != nil {
			return sendErr
		}
		return sendResource(stream, &resourcepb.ConnectionStreamEvent{
			Version:         contract.ResourceWire,
			ConnectionsJson: out.GetJson(),
		})
	}
	closeStream := obs.StreamOpened("watch_connections")
	defer closeStream()
	finish := func(err error) error {
		wireErr := rpcErrorContext(ctx, "watch_connections", s.owner.classify(err))
		logging.Default().Debugw(ctx, "watch connections relay finished", "operation", "watch_connections", "error_code", obs.ErrorCode(err, resourcev2.ErrorCode(err)))
		return wireErr
	}
	return relayAncillaryEvents(ctx, cancel, events, done, send, finish, "connection")
}

// streamActionHandler serves one ready event, then progress and affected events,
// then one terminal event. The relay supplies a missing terminal event based on
// the producer's return and context (finish). CancelAction or a descriptor deadline
// ends the producer's context, not the relay's, so queued events still cross first.
func streamActionHandler(srv any, stream grpc.ServerStream) (result error) {
	s, ok := srv.(*ancillaryServer)
	if !ok {
		return rpcError(actionoutcome.MarkRefused(invalid("invalid ancillary server")))
	}
	r := &resourcepb.ActionStreamRequest{}
	e := &envelope{message: r}
	if err := stream.RecvMsg(e); err != nil {
		return rpcError(actionoutcome.MarkRefused(invalid("malformed action stream request")))
	}
	if e.err != nil {
		return rpcError(actionoutcome.MarkRefused(e.err))
	}
	if r.GetVersion() != contract.ResourceWire {
		return rpcError(actionoutcome.MarkRefused(unsupported("unsupported stream wire version")))
	}
	// A dry run is a finite request: a stream that carried one would run the action.
	if r.GetAction().GetDryRun() {
		return rpcError(actionoutcome.MarkRefused(invalid("a stream cannot be a dry run")))
	}
	// A delegation is one finite call's grant: a stream outlives its first reply.
	if len(r.GetAction().GetDelegationToken()) != 0 {
		return rpcError(actionoutcome.MarkRefused(invalid("a stream carries no delegation token")))
	}
	in, err := resourcev2.FromProtoActionRequest(r.Action)
	if err != nil {
		return rpcError(actionoutcome.MarkRefused(err))
	}
	if err = checkDispatchPin(in); err != nil {
		return rpcError(actionoutcome.MarkRefused(err))
	}
	if err = s.owner.admitRevision(stream.Context(), in); err != nil {
		return rpcError(actionoutcome.MarkRefused(err))
	}
	base, err := streamContext(stream, s)
	if err != nil {
		return rpcError(actionoutcome.MarkRefused(err))
	}
	// SDK servers already adopt the caller's traceparent in their interceptor
	// chain; RegisterServer is also used on plain servers, so adopt it here too.
	base, span := startActionTrace(traceprop.ExtractIncoming(base), "resource.action.stream.server",
		trace.SpanKindServer, in)
	a := &actionRelay{s: s, stream: stream, span: span, stage: "admission"}
	defer func() {
		if result == nil && a.eventErrorCode != "" {
			finishActionTrace(span, a.stage, resourcev2.NewError(a.eventErrorCode, ""))
		} else {
			finishActionTrace(span, a.stage, result)
		}
	}()
	ctx, cancel := context.WithCancel(base)
	defer cancel()
	if fenceErr := s.owner.checkActionRoute(ctx, r.GetAction().GetRoute()); fenceErr != nil {
		actionRejected(ctx, span, "fence", fenceErr)
		return rpcErrorContext(ctx, "stream_action", actionoutcome.MarkRefused(s.owner.classify(fenceErr)))
	}
	admit := in
	admit.ExpectedDescriptor = nil // The resolver below checks the actual pin against both declarations.
	if _, err = resourcev2.AdmitStreamingAction(ctx, s.owner.impl, admit); err != nil {
		actionRejected(ctx, span, "admission", err)
		return rpcErrorContext(ctx, "stream_action", actionoutcome.MarkRefused(err))
	}
	span.AddEvent("action.admitted")
	descriptor, err := resourcev2.ResolveAdvertisedActionDescriptor(ctx, s.owner.impl, in, true)
	if err != nil {
		actionRejected(ctx, span, "descriptor", err)
		return rpcErrorContext(ctx, "stream_action", actionoutcome.MarkRefused(err))
	}
	span.AddEvent("action.descriptor_resolved", trace.WithAttributes(attribute.Bool("described", descriptor != nil)))
	p, ok := s.owner.impl.(resourcev2.StreamingActioner)
	if !ok {
		unsupportedErr := unsupported("streaming action unsupported")
		obs.Reject(ctx, nil, "stream_action", resourcev2.ErrorCode(unsupportedErr))
		actionRejected(ctx, span, "admission", unsupportedErr)
		return rpcErrorContext(ctx, "stream_action", actionoutcome.MarkRefused(unsupportedErr))
	}
	if a.validators, err = compileActionEventValidators(descriptor); err != nil {
		actionRejected(ctx, span, "descriptor", err)
		return rpcErrorContext(ctx, "stream_action", actionoutcome.MarkRefused(err))
	}
	op, err := s.owner.operations.start(ctx, in.OperationID, descriptor)
	if err != nil {
		actionRejected(ctx, span, "operation", err)
		// The run that holds this ID may be writing: nothing is proven.
		return rpcErrorContext(ctx, "stream_action", err)
	}
	a.stage = "pre_ready"
	closeStream := obs.StreamOpened("stream_action")
	defer closeStream()
	events := make(chan sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation], 1)
	done := make(chan error, 1)
	go func() {
		producerErr := p.StreamAction(op.ctx, in, events)
		// The cause is read once, here, with the ID released: a CancelAction that comes
		// later finds nothing and cannot turn the error into a cancellation.
		a.cause = op.end()
		done <- producerErr
	}()
	err = relayAncillaryEvents(
		ctx, cancel, events, done,
		func(v sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]) error {
			return a.send(ctx, v)
		},
		func(err error) error { return a.finish(ctx, err) },
		"action",
	)
	// The host stops reading at the terminal event and cancels the stream, so the relay can
	// see the cancellation before it sees the producer return. The outcome has been delivered:
	// the call has not failed, and the span must not say it did.
	if a.terminal && base.Err() != nil {
		if code := status.Code(err); code == grpcodes.Canceled || code == grpcodes.DeadlineExceeded {
			return nil
		}
	}
	return err
}

// actionRelay is one StreamAction call as the server relays it to the host. Its
// callbacks run on the relay's goroutine only, except that cause is set by the
// producer's goroutine before it reports its result.
type actionRelay struct {
	s          *ancillaryServer
	stream     grpc.ServerStream
	span       trace.Span
	validators actionEventValidators
	sequence   actionStreamSequence

	stage          string
	eventErrorCode string
	terminal       bool
	// cause is why the producer's context ended, read when the producer returned.
	cause error
}

// send relays one event of the producer. It refuses an event after the terminal
// event and any other violation of the stream protocol.
func (a *actionRelay) send(ctx context.Context, v sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]) error {
	if a.terminal {
		return actionoutcome.MarkUnknown(invalid("action event after terminal event"))
	}
	if err := a.s.sendActionEvent(ctx, a.stream, &a.sequence, a.validators, v); err != nil {
		return actionoutcome.MarkUnknown(err)
	}
	if v.Type == sdkaction.EventReady {
		a.stage = "post_ready"
		a.span.AddEvent("action.ready")
		a.span.AddEvent("action.readiness", trace.WithAttributes(attribute.String("action_phase", a.stage)))
	}
	if code := noteActionOutcome(a.span, a.stage, v); code != "" {
		a.eventErrorCode = code
	}
	_, a.terminal = v.Type.Outcome()
	return nil
}

// finish ends the stream once the producer has returned producerErr and the
// events it queued have been relayed. Before ready a failure is an establishment
// failure, and the stream ends with its status. After ready, the stream ends with
// the producer's own terminal event, or else with the one terminalEvent names.
func (a *actionRelay) finish(ctx context.Context, producerErr error) error {
	if !a.sequence.ready {
		if producerErr != nil {
			return a.statusFailure(ctx, producerErr)
		}
		actionReadinessViolation(ctx, "completed_without_ready")
		return rpcError(actionoutcome.MarkUnknown(invalid("action completed without native readiness")))
	}
	if a.terminal {
		return nil
	}
	event, sent := a.terminalEvent(ctx, producerErr)
	if !sent {
		return a.statusFailure(ctx, producerErr)
	}
	return rpcError(a.send(ctx, event))
}

// terminalEvent is the terminal event the SDK sends for a producer that returned
// producerErr after ready without sending one. sent is false when the stream ends
// with its status and no event, so that the host reads an outcome it does not know:
// the producer's context ended for a reason that is neither the host's cancel nor
// the deadline (the generation retired, the host closed the stream).
func (a *actionRelay) terminalEvent(ctx context.Context, producerErr error) (event sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation], sent bool) {
	switch {
	case producerErr == nil:
		return sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{Type: sdkaction.EventComplete}, true
	case actionoutcome.IsUnknown(producerErr):
		return sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{
			Type:  sdkaction.EventUnknown,
			Error: actionFailure(ctx, a.s.owner.classify(producerErr)),
		}, true
	case errors.Is(a.cause, errCancelRequested):
		return sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{Type: sdkaction.EventCancelled}, true
	case errors.Is(a.cause, errDeadline):
		// A run past its deadline may have written, unless its producer proves that it did not. A run that named a
		// resource it wrote to has nothing left to prove.
		typ := sdkaction.EventUnknown
		failure := &resourcev2.ResourceOperationError{Code: timeoutCode, Message: actionDeadlineMessage}
		if actionoutcome.IsRefused(producerErr) && !a.sequence.named {
			typ, failure.Err = sdkaction.EventError, producerErr
		}
		return sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{
			Type:  typ,
			Error: failure,
		}, true
	case a.cause != nil:
		return event, false
	}
	// What a finite action would answer as unknown ends a stream as unknown. A run that named a resource it wrote to
	// has no proof left: its class alone says how it ended.
	classified := a.s.owner.classify(producerErr)
	if a.sequence.named {
		classified = actionoutcome.Unproven(classified)
	}
	answered := actionoutcome.Answered(classified, resourcev2.ErrorCode(classified))
	typ := sdkaction.EventError
	if actionoutcome.IsUnknown(answered) {
		typ = sdkaction.EventUnknown
	}
	failure := actionFailure(ctx, answered)
	if actionoutcome.IsRefused(answered) {
		failure.Err = answered // The proof stays with the event.
	}
	return sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{
		Type:  typ,
		Error: failure,
	}, true
}

// statusFailure ends the stream with the status of the error the producer returned.
func (a *actionRelay) statusFailure(ctx context.Context, err error) error {
	wireErr := rpcErrorContext(ctx, "stream_action", a.s.owner.answered(err))
	a.span.AddEvent("action.provider.failure", trace.WithAttributes(
		attribute.String("omniview.error.code", actionTraceErrorCode(wireErr)),
		attribute.String("omniview.action.stage", a.stage),
	))
	return wireErr
}

func (c *Client) openStream(ctx context.Context, index int, method string, request any) (grpc.ClientStream, error) {
	ctx, err := outgoingSession(c.announced(ctx))
	if err != nil {
		return nil, err
	}
	s, err := c.conn.NewStream(
		ctx,
		&resourcepb.ResourceAncillary_ServiceDesc.Streams[index],
		method,
		grpc.MaxCallRecvMsgSize(MaxWireBytes),
		grpc.MaxCallSendMsgSize(MaxWireBytes),
	)
	if err != nil {
		return nil, domainError(err)
	}
	// io.EOF from a send means the server already ended the stream, as one does
	// that has no such method: the first RecvMsg returns its status.
	if err = s.SendMsg(request); err == nil {
		err = s.CloseSend()
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, domainError(err)
	}
	return s, nil
}

// WatchConnections forwards connection snapshots until completion or cancellation without closing out.
func (c *Client) WatchConnections(ctx context.Context, out chan<- []types.Connection) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s, err := c.openStream(
		ctx,
		0,
		resourcepb.ResourceAncillary_WatchConnections_FullMethodName,
		&resourcepb.AncillaryRequest{Version: contract.ResourceWire, Operation: "watchConnections"},
	)
	if err != nil {
		return err
	}
	for {
		p := &resourcepb.ConnectionStreamEvent{}
		e := &envelope{message: p}
		if err = s.RecvMsg(e); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return domainError(err)
		}
		if e.err != nil {
			return e.err
		}
		if p.GetVersion() != contract.ResourceWire {
			return unsupported("unsupported stream response version")
		}
		var v []types.Connection
		if err = decodeConnection(p.ConnectionsJson, &v); err != nil {
			return err
		}
		c.received(&v)
		select {
		case out <- v:
		case <-ctx.Done():
			return domainError(ctx.Err())
		}
	}
}

// StreamAction forwards one ready event after native establishment, progress and
// affected events in stream order, then one terminal event, after which it returns nil.
// EOF after ready without a terminal event also returns nil; the caller reads that as
// an unknown outcome. An affected watermark marks the end of evidence reporting,
// not the outcome of the action. StreamAction does not close the caller's channel.
func (c *Client) StreamAction(
	ctx context.Context,
	in resourcev2.ActionRequest,
	out chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation],
) error {
	return c.streamAction(ctx, in, nil, out)
}

func (c *Client) streamAction(
	ctx context.Context,
	in resourcev2.ActionRequest,
	typ *resourcev2.ResourceType,
	out chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation],
) (result error) {
	ctx, span := startActionTrace(ctx, "resource.action.stream.client", trace.SpanKindClient, in)
	stage := "admission"
	var eventErrorCode string
	defer func() {
		if result == nil && eventErrorCode != "" {
			finishActionTrace(span, stage, resourcev2.NewError(eventErrorCode, ""))
		} else {
			finishActionTrace(span, stage, result)
		}
	}()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	p, descriptor, err := c.admitActionInput(ctx, in, typ, true)
	if err != nil {
		return actionoutcome.MarkRefused(err)
	}
	validators, err := compileActionEventValidators(descriptor)
	if err != nil {
		return actionoutcome.MarkRefused(err)
	}
	stage = "pre_ready"
	// The host dials this connection with its own options, which may lack the SDK
	// traceparent interceptor, so the action stream sets the header itself.
	ctx = traceprop.Inject(ctx)
	s, err := c.openStream(
		ctx,
		1,
		resourcepb.ResourceAncillary_StreamAction_FullMethodName,
		&resourcepb.ActionStreamRequest{Version: contract.ResourceWire, Action: p},
	)
	if err != nil {
		return actionoutcome.MarkUnknown(err)
	}
	var sequence actionStreamSequence
	for {
		v, receiveErr := c.receiveActionEvent(s, &sequence, validators)
		if receiveErr != nil {
			if errors.Is(receiveErr, io.EOF) {
				if !sequence.ready {
					actionReadinessViolation(ctx, "completed_without_ready")
					return actionoutcome.MarkUnknown(invalid("action completed without native readiness"))
				}
				return nil
			}
			return receiveErr
		}
		if v.Type == sdkaction.EventReady {
			stage = "post_ready"
			span.AddEvent("action.ready")
		}
		if code := noteActionOutcome(span, stage, v); code != "" {
			eventErrorCode = code
		}
		select {
		case out <- v:
		case <-ctx.Done():
			return actionoutcome.MarkUnknown(domainError(ctx.Err()))
		}
		if _, terminal := v.Type.Outcome(); terminal {
			return nil
		}
	}
}

type actionStreamSequence struct {
	ready    bool
	affected sdkaction.AffectedSequence
	// named says that the producer named a resource it wrote to: nothing proves afterwards that the run wrote nothing.
	named bool
}

// receiveActionEvent admits one envelope, readiness transition, event shape, and
// either an affected frame in sequence or data that meets the descriptor's constraint.
// EOF remains distinct for the stream's completion check.
func (c *Client) receiveActionEvent(
	stream grpc.ClientStream,
	sequence *actionStreamSequence,
	validators actionEventValidators,
) (sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation], error) {
	var zero sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]
	p := &resourcepb.ActionStreamEvent{}
	e := &envelope{message: p}
	if err := stream.RecvMsg(e); err != nil {
		if errors.Is(err, io.EOF) {
			return zero, err
		}
		err = domainError(err)
		// Before readiness an error with a classification is the plugin's answer, marked by the plugin. After it,
		// and for any error of the transport, nobody can say how far the action came.
		var answered *resourcev2.ResourceOperationError
		if sequence.ready || !errors.As(err, &answered) {
			err = actionoutcome.MarkUnknown(err)
		}
		return zero, err
	}
	if e.err != nil {
		return zero, actionoutcome.MarkUnknown(e.err)
	}
	v, err := decodeActionEvent(p, &sequence.ready, c.announces(resourcev2.FeatureActivityRun))
	if err != nil {
		return zero, actionoutcome.MarkUnknown(err)
	}
	if v.Affected != nil {
		if err = sequence.affected.Accept(v.Affected); err != nil {
			return zero, actionoutcome.MarkUnknown(affectedFrameError(err))
		}
		sequence.named = sequence.named || len(v.Affected.Resources) > 0
	} else if err = validators.validateData(v); err != nil {
		return zero, actionoutcome.MarkUnknown(err)
	}
	// What the sending side holds, this side holds too, for a plugin that sends it all the same.
	if sequence.named && v.Error != nil && resourcev2.IsWriteRefused(v.Error) {
		return zero, actionoutcome.MarkUnknown(invalid("a run that named a resource cannot prove that nothing was written"))
	}
	return v, nil
}

// sendActionEvent checks readiness, event shape, and the declared data constraint or
// affected frame sequence. The catalog says what may start, and is checked before the
// producer runs. Work that runs reports its readiness, its events and its outcome
// whatever the catalog became: it may have written before it was ready, and it may have
// changed the catalog itself.
func (s *ancillaryServer) sendActionEvent(
	ctx context.Context,
	stream grpc.ServerStream,
	sequence *actionStreamSequence,
	validators actionEventValidators,
	v sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation],
) error {
	if v.Type == sdkaction.EventReady {
		if sequence.ready {
			actionReadinessViolation(ctx, "duplicate_ready")
			return invalid("duplicate action readiness")
		}
	} else if !sequence.ready {
		actionReadinessViolation(ctx, "event_before_ready")
		return invalid("action event before native readiness")
	}
	if err := validateActionEventShape(v); err != nil {
		return err
	}
	if v.Affected != nil {
		if err := sequence.affected.Accept(v.Affected); err != nil {
			return affectedFrameError(err)
		}
		sequence.named = sequence.named || len(v.Affected.Resources) > 0
		// Older peers cannot read this event or its payload.
		if !announcesActionReceipts(ctx) {
			return nil
		}
		payload, err := v.Affected.MarshalJSON()
		if err != nil {
			return affectedFrameError(err)
		}
		return sendResource(stream, &resourcepb.ActionStreamEvent{
			Version: contract.ResourceWire, Type: string(v.Type), AffectedJson: payload,
		})
	}
	if err := validators.validateData(v); err != nil {
		return err
	}
	out := &resourcepb.ActionStreamEvent{Version: contract.ResourceWire, Type: string(v.Type)}
	if v.Activity != nil {
		activity := v.Activity.WithoutRun()
		if announcesActivityRun(ctx) {
			activity = v.Activity.WithBoundedRun()
		}
		v.Activity = &activity
		if err := resourcev2.ValidateActivityPresentation(*v.Activity); err != nil {
			return err
		}
		payload, err := json.Marshal(v.Activity.WithoutFormHints())
		if err != nil {
			return err
		}
		out.ActivityJson = payload
	}
	if v.Error != nil {
		out.ErrorCode = resourcev2.ErrorCode(v.Error)
		// Carry the sentence only when the host announces the extension.
		if announcesActionCancellation(ctx) {
			out.ErrorMessage = carriedMessage(v.Error)
		}
		out.WriteRefused = v.Type == sdkaction.EventError && !sequence.named && resourcev2.IsWriteRefused(v.Error) &&
			announcesFeature(ctx, resourcev2.FeatureStreamWriteProof)
	}
	if v.Data != nil {
		p, err := resourcev2.ToProtoValue(*v.Data)
		if err != nil {
			return err
		}
		out.Data = p
	}
	if err := sendResource(stream, out); err != nil {
		return err
	}
	if v.Type == sdkaction.EventReady {
		sequence.ready = true
	}
	return nil
}

func affectedFrameError(err error) error {
	if errors.Is(err, sdkaction.ErrLimit) {
		return limited("affected action frame exceeds limit")
	}
	return invalid("invalid affected action frame")
}

// relayAncillaryEvents cancels and joins the producer on every exit, draining queued events after completion.
func relayAncillaryEvents[T any](
	ctx context.Context,
	cancel context.CancelFunc,
	events <-chan T,
	done <-chan error,
	send func(T) error,
	finish func(error) error,
	channel string,
) error {
	joined := false
	defer func() {
		cancel()
		if !joined {
			<-done //nolint:errcheck // Join after cancellation; the selected stream failure already owns the result.
		}
	}()
	deliver := func(v T, ok bool) error {
		if !ok {
			return rpcError(invalid("provider closed caller-owned " + channel + " channel"))
		}
		return rpcError(send(v))
	}
	for {
		select {
		case <-ctx.Done():
			return rpcError(ctx.Err())
		case v, ok := <-events:
			if err := deliver(v, ok); err != nil {
				return err
			}
		case err := <-done:
			joined = true
			return drainAncillaryEvents(events, deliver, finish, err)
		}
	}
}

func drainAncillaryEvents[T any](
	events <-chan T,
	deliver func(T, bool) error,
	finish func(error) error,
	producerErr error,
) error {
	for {
		select {
		case v, ok := <-events:
			if err := deliver(v, ok); err != nil {
				return err
			}
		default:
			return finish(producerErr)
		}
	}
}

// genericActionFailure is the fallback sentence when an error event carries none.
const genericActionFailure = "action operation failed"

// unknownActionOutcome is the sentence of an unknown event whose plugin sent none: the
// action did not fail as far as anyone knows, its outcome is not known.
const unknownActionOutcome = "action outcome is not known"

// errNothingWritten is the cause of an action error that came with the proof that nothing was written.
var errNothingWritten = errors.New("the plugin proved that nothing was written")

func decodeActionEvent(
	p *resourcepb.ActionStreamEvent, ready *bool, keepsRuns bool,
) (sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation], error) {
	var zero sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]
	if p.GetVersion() != contract.ResourceWire {
		return zero, unsupported("unsupported stream response version")
	}
	if p.Type == string(sdkaction.EventReady) {
		if *ready || p.ErrorCode != "" {
			return zero, invalid("invalid action readiness")
		}
	} else if !*ready {
		actionReadinessViolation(context.Background(), "event_before_ready")
		return zero, invalid("action event before native readiness")
	}
	v := sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{Type: sdkaction.EventType(p.Type)}
	if v.Type == sdkaction.EventAffected {
		if len(p.AffectedJson) == 0 || p.Data != nil || len(p.ActivityJson) != 0 ||
			p.GetErrorCode() != "" || p.GetErrorMessage() != "" || p.GetWriteRefused() {
			return zero, invalid("affected action event requires only an affected frame")
		}
		var frame sdkaction.AffectedFrame
		if err := frame.UnmarshalJSON(p.AffectedJson); err != nil {
			return zero, affectedFrameError(err)
		}
		v.Affected = &frame
		return v, nil
	}
	if len(p.AffectedJson) != 0 {
		return zero, invalid("only affected action events can carry an affected frame")
	}
	if len(p.ActivityJson) != 0 {
		if len(p.ActivityJson) > resourcev2.MaxActivityPresentationBytes {
			return zero, invalid("activity presentation exceeds limit")
		}
		var presentation resourcev2.ActivityPresentation
		if err := json.Unmarshal(p.ActivityJson, &presentation); err != nil {
			return zero, invalid("invalid activity presentation")
		}
		if !keepsRuns {
			presentation.Run = nil // Before it is validated: nobody asked for it.
		}
		presentation = presentation.WithReceivedRun()
		if err := resourcev2.ValidateActivityPresentation(presentation); err != nil {
			return zero, err
		}
		v.Activity = &presentation
	}
	if p.Data != nil {
		data, err := resourcev2.FromProtoValue(p.Data)
		if err != nil {
			return zero, err
		}
		v.Data = &data
	}
	if p.ErrorCode != "" && !resourcev2.IsErrorCode(p.ErrorCode) {
		return zero, resourcev2.NewError("INTERNAL", "invalid action error classification")
	}
	if p.ErrorCode != "" {
		// A sentence that is too long, or not UTF-8, is dropped: the classification stands.
		message := boundedMessage(p.ErrorMessage)
		if message == "" {
			message = genericActionFailure
			if p.Type == string(sdkaction.EventUnknown) {
				message = unknownActionOutcome
			}
		}
		v.Error = &resourcev2.ResourceOperationError{Code: p.ErrorCode, Message: message}
	} else if p.ErrorMessage != "" {
		return zero, invalid("action error message without a classification")
	}
	if p.GetWriteRefused() {
		if v.Type != sdkaction.EventError || v.Error == nil {
			return zero, invalid("only an action error can prove that nothing was written")
		}
		v.Error.Err = actionoutcome.MarkRefused(errNothingWritten)
	}
	if err := validateActionEventShape(v); err != nil {
		return zero, err
	}
	if v.Type == sdkaction.EventReady {
		*ready = true
	}
	return v, nil
}

// noteActionOutcome records on span an event that fails or cancels the action, and
// returns the class the trace of the stream carries for it: the code of the event's
// error, or CANCELLED for the event that ends a cancelled action. It records nothing,
// and returns "", for every other event.
func noteActionOutcome(span trace.Span, stage string, v sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]) string {
	if v.Error != nil {
		code := resourcev2.ErrorCode(v.Error)
		span.AddEvent("action.provider.error", trace.WithAttributes(
			attribute.String("omniview.error.code", code),
			attribute.String("omniview.action.stage", stage),
		))
		return code
	}
	if v.Type == sdkaction.EventCancelled {
		span.AddEvent("action.cancelled", trace.WithAttributes(attribute.String("omniview.action.stage", stage)))
		return "CANCELLED"
	}
	return ""
}

// validateActionEventShape checks what an event of each type may carry. Only an
// affected event carries an affected frame, which must be its sole payload.
func validateActionEventShape(v sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]) error {
	if v.Type == sdkaction.EventAffected {
		if v.Affected == nil || v.Data != nil || v.Error != nil || v.Activity != nil {
			return invalid("affected action event requires only an affected frame")
		}
		return nil
	}
	if v.Affected != nil {
		return invalid("only affected action events can carry an affected frame")
	}
	switch v.Type {
	case sdkaction.EventReady:
		if v.Data != nil || v.Error != nil {
			return invalid("ready event cannot carry data or error")
		}
	case sdkaction.EventProgress:
		if v.Error != nil {
			return invalid("progress event cannot carry error")
		}
		if v.Data == nil && v.Activity == nil {
			return invalid("action data required")
		}
	case sdkaction.EventComplete:
		if v.Error != nil {
			return invalid("complete event cannot carry error")
		}
	case sdkaction.EventError:
		if v.Data != nil {
			return invalid("error event cannot carry data")
		}
		if v.Error == nil {
			return invalid("error event requires an error")
		}
	case sdkaction.EventCancelled:
		if v.Data != nil || v.Error != nil {
			return invalid("cancelled event cannot carry data or error")
		}
	case sdkaction.EventUnknown:
		if v.Data != nil {
			return invalid("unknown event cannot carry data")
		}
	case "":
		return invalid("missing action event type")
	default:
		return invalid("unsupported action event type")
	}
	return nil
}

// actionEventValidators retain a stream's immutable progress and output
// assertions. A missing validator leaves data subject to tagged Value admission.
type actionEventValidators struct {
	progress *sdkaction.Validator
	complete *sdkaction.Validator
}

func compileActionEventValidators(descriptor *sdkaction.Descriptor) (actionEventValidators, error) {
	var validators actionEventValidators
	if descriptor == nil {
		return validators, nil
	}
	var err error
	if descriptor.ProgressSchema != nil {
		validators.progress, err = resourcev2.CompileSchema(*descriptor.ProgressSchema)
		if err != nil {
			return actionEventValidators{}, err
		}
	}
	if descriptor.OutputSchema != nil {
		validators.complete, err = resourcev2.CompileSchema(*descriptor.OutputSchema)
		if err != nil {
			return actionEventValidators{}, err
		}
	}
	return validators, nil
}

func (validators actionEventValidators) validateData(
	v sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation],
) error {
	if v.Data == nil {
		return nil
	}
	var validator *sdkaction.Validator
	switch v.Type {
	case sdkaction.EventProgress:
		validator = validators.progress
	case sdkaction.EventComplete:
		validator = validators.complete
	default:
		return nil // Event shape validation has already refused unexpected data.
	}
	if validator == nil {
		return resourcev2.ValidateValue(*v.Data)
	}
	return resourcev2.ValidateCompiledSchemaValue(validator, *v.Data)
}
