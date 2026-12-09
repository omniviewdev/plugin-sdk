package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"

	"github.com/omniviewdev/plugin-sdk/internal/obs"
	logging "github.com/omniviewdev/plugin-sdk/log"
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
	if r.Version != resourcev2.WireVersion {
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
		out, err := presentationJSON(v)
		if err != nil {
			return err
		}
		return sendResource(stream, &resourcepb.ConnectionStreamEvent{
			Version:         resourcev2.WireVersion,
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

// streamActionHandler serves one action stream: exactly one ready event, then
// progress events, then exactly one terminal event. A producer that returns
// without sending a terminal event gets the one its return and the end of its
// context call for (finish). The producer runs under its own context, which the
// host's CancelAction and the deadline of the descriptor end; the relay keeps the
// stream's context, so what the producer sent before it returned still crosses
// before the terminal event.
func streamActionHandler(srv any, stream grpc.ServerStream) (result error) {
	s, ok := srv.(*ancillaryServer)
	if !ok {
		return rpcError(invalid("invalid ancillary server"))
	}
	r := &resourcepb.ActionStreamRequest{}
	e := &envelope{message: r}
	if err := stream.RecvMsg(e); err != nil {
		return rpcError(invalid("malformed action stream request"))
	}
	if e.err != nil {
		return rpcError(e.err)
	}
	if r.Version != resourcev2.WireVersion {
		return rpcError(unsupported("unsupported stream wire version"))
	}
	in, err := resourcev2.FromProtoActionRequest(r.Action)
	if err != nil {
		return rpcError(err)
	}
	base, err := streamContext(stream, s)
	if err != nil {
		return rpcError(err)
	}
	base, span := startActionTrace(actionTraceIncoming(base), "resource.action.stream.server", trace.SpanKindServer, in)
	a := &actionRelay{s: s, stream: stream, route: r.Action.GetRoute(), span: span, stage: "admission"}
	defer func() {
		if result == nil && a.eventErrorCode != "" {
			finishActionTrace(span, a.stage, resourcev2.NewError(a.eventErrorCode, ""))
		} else {
			finishActionTrace(span, a.stage, result)
		}
	}()
	ctx, cancel := context.WithCancel(base)
	defer cancel()
	if fenceErr := s.owner.checkActionRoute(ctx, a.route); fenceErr != nil {
		actionRejected(ctx, span, "fence", fenceErr)
		return rpcErrorContext(ctx, "stream_action", s.owner.classify(fenceErr))
	}
	if _, err = resourcev2.AdmitStreamingAction(ctx, s.owner.impl, in); err != nil {
		actionRejected(ctx, span, "admission", err)
		return rpcErrorContext(ctx, "stream_action", err)
	}
	span.AddEvent("action.admitted")
	a.descriptor, err = resourcev2.ResolveActionDescriptor(ctx, s.owner.impl, in, true)
	if err != nil {
		actionRejected(ctx, span, "descriptor", err)
		return rpcErrorContext(ctx, "stream_action", err)
	}
	span.AddEvent("action.descriptor_resolved", trace.WithAttributes(attribute.Bool("described", a.descriptor != nil)))
	p, ok := s.owner.impl.(resourcev2.StreamingActioner)
	if !ok {
		unsupportedErr := unsupported("streaming action unsupported")
		obs.Reject(ctx, nil, "stream_action", resourcev2.ErrorCode(unsupportedErr))
		actionRejected(ctx, span, "admission", unsupportedErr)
		return rpcErrorContext(ctx, "stream_action", unsupportedErr)
	}
	op, err := s.owner.operations.start(ctx, in.OperationID, a.descriptor)
	if err != nil {
		actionRejected(ctx, span, "operation", err)
		return rpcErrorContext(ctx, "stream_action", err)
	}
	a.stage = "pre_ready"
	closeStream := obs.StreamOpened("stream_action")
	defer closeStream()
	events := make(chan resourcev2.ActionEvent, 1)
	done := make(chan error, 1)
	go func() {
		producerErr := p.StreamAction(op.ctx, in, events)
		// The cause is read once, here, with the ID released: a CancelAction that comes
		// later finds nothing and cannot turn the error into a cancellation.
		a.cause = op.end()
		done <- producerErr
	}()
	return relayAncillaryEvents(
		ctx, cancel, events, done,
		func(v resourcev2.ActionEvent) error { return a.send(ctx, v) },
		func(err error) error { return a.finish(ctx, err) },
		"action",
	)
}

// actionRelay is one StreamAction call as the server relays it to the host. Its
// callbacks run on the relay's goroutine only, except that cause is set by the
// producer's goroutine before it reports its result.
type actionRelay struct {
	s          *ancillaryServer
	stream     grpc.ServerStream
	route      *resourcepb.AccessRoute
	span       trace.Span
	descriptor *resourcev2.ActionDescriptor

	stage          string
	eventErrorCode string
	ready          bool
	terminal       bool
	// cause is why the producer's context ended, read when the producer returned.
	cause error
}

// send relays one event of the producer. It refuses an event after the terminal
// event, and everything else the protocol does not allow, with INVALID_REQUEST.
func (a *actionRelay) send(ctx context.Context, v resourcev2.ActionEvent) error {
	if a.terminal {
		return invalid("action event after terminal event")
	}
	if err := a.s.sendActionEvent(ctx, a.stream, a.route, &a.ready, a.descriptor, v); err != nil {
		return err
	}
	if v.Type == resourcev2.ActionEventReady {
		a.stage = "post_ready"
		a.span.AddEvent("action.ready")
		a.span.AddEvent("action.readiness", trace.WithAttributes(attribute.String("action_phase", a.stage)))
	}
	if code := noteActionOutcome(a.span, a.stage, v); code != "" {
		a.eventErrorCode = code
	}
	a.terminal = terminalActionEvent(v.Type)
	return nil
}

// finish ends the stream once the producer has returned producerErr and the
// events it queued have been relayed. Before ready a failure is an establishment
// failure, and the stream ends with its status. After ready, the stream ends with
// the producer's own terminal event, or else with the one terminalEvent names.
func (a *actionRelay) finish(ctx context.Context, producerErr error) error {
	if !a.ready {
		if producerErr != nil {
			return a.statusFailure(ctx, producerErr)
		}
		actionReadinessViolation(ctx, "completed_without_ready")
		return rpcError(invalid("action completed without native readiness"))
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
func (a *actionRelay) terminalEvent(ctx context.Context, producerErr error) (event resourcev2.ActionEvent, sent bool) {
	switch {
	case producerErr == nil:
		return resourcev2.ActionEvent{Type: resourcev2.ActionEventComplete}, true
	case errors.Is(a.cause, errCancelRequested):
		return resourcev2.ActionEvent{Type: resourcev2.ActionEventCancelled}, true
	case errors.Is(a.cause, errDeadline):
		return resourcev2.ActionEvent{
			Type:  resourcev2.ActionEventError,
			Error: &resourcev2.ResourceOperationError{Code: "TIMEOUT", Message: actionDeadlineMessage},
		}, true
	case a.cause != nil:
		return resourcev2.ActionEvent{}, false
	}
	return resourcev2.ActionEvent{
		Type:  resourcev2.ActionEventError,
		Error: actionFailure(ctx, a.s.owner.classify(producerErr)),
	}, true
}

// statusFailure ends the stream with the status of the error the producer returned.
func (a *actionRelay) statusFailure(ctx context.Context, err error) error {
	wireErr := rpcErrorContext(ctx, "stream_action", a.s.owner.classify(err))
	a.span.AddEvent("action.provider.failure", trace.WithAttributes(
		attribute.String("omniview.error.code", actionTraceErrorCode(wireErr)),
		attribute.String("omniview.action.stage", a.stage),
	))
	return wireErr
}

func (c *Client) openStream(ctx context.Context, index int, method string, request any) (grpc.ClientStream, error) {
	ctx, err := outgoingSession(announceFeatureExtensions(ctx))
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
		&resourcepb.AncillaryRequest{Version: resourcev2.WireVersion, Operation: "watchConnections"},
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
		if p.Version != resourcev2.WireVersion {
			return unsupported("unsupported stream response version")
		}
		var v []types.Connection
		if err = decodeConnection(p.ConnectionsJson, &v); err != nil {
			return err
		}
		select {
		case out <- v:
		case <-ctx.Done():
			return domainError(ctx.Err())
		}
	}
}

// StreamAction forwards the events of an action stream: exactly one ready event after
// native establishment, progress events, then exactly one terminal event, after which it
// returns nil. A stream that ends after ready with no terminal event returns nil as well,
// and the caller reads that as an outcome it does not know, as every stream of a plugin
// older than the terminal events ends. It leaves out open.
func (c *Client) StreamAction(
	ctx context.Context,
	in resourcev2.ActionRequest,
	out chan<- resourcev2.ActionEvent,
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
	if in.OperationID != "" {
		if err := c.requireActionCancellation(ctx); err != nil {
			return err
		}
	}
	if _, err := resourcev2.AdmitStreamingAction(ctx, c, in); err != nil {
		return err
	}
	var descriptor *resourcev2.ActionDescriptor
	if in.ExpectedDescriptor != nil {
		var err error
		descriptor, err = resourcev2.ResolveActionDescriptor(ctx, c, in, true)
		if err != nil {
			return err
		}
	}
	p, err := resourcev2.ToProtoActionRequest(in)
	if err != nil {
		return err
	}
	stage = "pre_ready"
	ctx = actionTraceOutgoing(ctx)
	s, err := c.openStream(
		ctx,
		1,
		resourcepb.ResourceAncillary_StreamAction_FullMethodName,
		&resourcepb.ActionStreamRequest{Version: resourcev2.WireVersion, Action: p},
	)
	if err != nil {
		return err
	}
	ready := false
	for {
		v, receiveErr := receiveActionEvent(s, &ready, descriptor)
		if receiveErr != nil {
			if errors.Is(receiveErr, io.EOF) {
				if !ready {
					actionReadinessViolation(ctx, "completed_without_ready")
					return invalid("action completed without native readiness")
				}
				return nil
			}
			return receiveErr
		}
		if v.Type == resourcev2.ActionEventReady {
			stage = "post_ready"
			span.AddEvent("action.ready")
		}
		if code := noteActionOutcome(span, stage, v); code != "" {
			eventErrorCode = code
		}
		select {
		case out <- v:
		case <-ctx.Done():
			return domainError(ctx.Err())
		}
		if terminalActionEvent(v.Type) {
			return nil
		}
	}
}

// receiveActionEvent admits one envelope, readiness transition, event shape, and the
// data constraint the descriptor declares. EOF remains distinct for the stream's
// completion check.
func receiveActionEvent(
	stream grpc.ClientStream,
	ready *bool,
	descriptor *resourcev2.ActionDescriptor,
) (resourcev2.ActionEvent, error) {
	p := &resourcepb.ActionStreamEvent{}
	e := &envelope{message: p}
	if err := stream.RecvMsg(e); err != nil {
		if errors.Is(err, io.EOF) {
			return resourcev2.ActionEvent{}, err
		}
		return resourcev2.ActionEvent{}, domainError(err)
	}
	if e.err != nil {
		return resourcev2.ActionEvent{}, e.err
	}
	v, err := decodeActionEvent(p, ready)
	if err != nil {
		return resourcev2.ActionEvent{}, err
	}
	if err = validateActionEventData(descriptor, v); err != nil {
		return resourcev2.ActionEvent{}, err
	}
	return v, nil
}

// sendActionEvent sends one event the protocol allows: the catalog route still holds
// (a plugin action has none), ready comes first and once, the event has the shape of
// its type, and its data meets the constraint the descriptor declares. A descriptor is
// nil when the action is not described.
func (s *ancillaryServer) sendActionEvent(
	ctx context.Context,
	stream grpc.ServerStream,
	route *resourcepb.AccessRoute,
	ready *bool,
	descriptor *resourcev2.ActionDescriptor,
	v resourcev2.ActionEvent,
) error {
	if err := s.owner.checkActionRoute(ctx, route); err != nil {
		return err
	}
	if v.Type == resourcev2.ActionEventReady {
		if *ready {
			actionReadinessViolation(ctx, "duplicate_ready")
			return invalid("duplicate action readiness")
		}
	} else if !*ready {
		actionReadinessViolation(ctx, "event_before_ready")
		return invalid("action event before native readiness")
	}
	if err := validateActionEventShape(v); err != nil {
		return err
	}
	if err := validateActionEventData(descriptor, v); err != nil {
		return err
	}
	out := &resourcepb.ActionStreamEvent{Version: resourcev2.WireVersion, Type: string(v.Type)}
	if v.Activity != nil {
		if err := resourcev2.ValidateActivityPresentation(*v.Activity); err != nil {
			return err
		}
		payload, err := json.Marshal(v.Activity)
		if err != nil {
			return err
		}
		out.ActivityJson = payload
	}
	if v.Error != nil {
		out.ErrorCode = resourcev2.ErrorCode(v.Error)
		// A host that did not announce the trait refuses a field it does not know,
		// and would turn the real error into UNSUPPORTED.
		if announcesActionCancellation(ctx) {
			out.ErrorMessage = carriedMessage(v.Error)
		}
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
	if v.Type == resourcev2.ActionEventReady {
		*ready = true
	}
	return nil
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

// genericActionFailure is the sentence of an error event whose plugin sent none: one
// older than the sentences, or an error whose class carries none.
const genericActionFailure = "action operation failed"

// unknownActionOutcome is the sentence of an unknown event whose plugin sent none: the
// action did not fail as far as anyone knows, its outcome is not known.
const unknownActionOutcome = "action outcome is not known"

func decodeActionEvent(p *resourcepb.ActionStreamEvent, ready *bool) (resourcev2.ActionEvent, error) {
	if p.Version != resourcev2.WireVersion {
		return resourcev2.ActionEvent{}, unsupported("unsupported stream response version")
	}
	if p.Type == string(resourcev2.ActionEventReady) {
		if *ready || p.ErrorCode != "" {
			return resourcev2.ActionEvent{}, invalid("invalid action readiness")
		}
		*ready = true
	} else if !*ready {
		actionReadinessViolation(context.Background(), "event_before_ready")
		return resourcev2.ActionEvent{}, invalid("action event before native readiness")
	}
	v := resourcev2.ActionEvent{Type: resourcev2.ActionEventType(p.Type)}
	if len(p.ActivityJson) != 0 {
		if len(p.ActivityJson) > resourcev2.MaxActivityPresentationBytes {
			return resourcev2.ActionEvent{}, invalid("activity presentation exceeds limit")
		}
		var presentation resourcev2.ActivityPresentation
		if err := json.Unmarshal(p.ActivityJson, &presentation); err != nil {
			return resourcev2.ActionEvent{}, invalid("invalid activity presentation")
		}
		if err := resourcev2.ValidateActivityPresentation(presentation); err != nil {
			return resourcev2.ActionEvent{}, err
		}
		v.Activity = &presentation
	}
	if p.Data != nil {
		data, err := resourcev2.FromProtoValue(p.Data)
		if err != nil {
			return resourcev2.ActionEvent{}, err
		}
		v.Data = &data
	}
	if p.ErrorCode != "" && !resourcev2.IsErrorCode(p.ErrorCode) {
		return resourcev2.ActionEvent{}, resourcev2.NewError("INTERNAL", "invalid action error classification")
	}
	if p.ErrorCode != "" {
		// A sentence that is too long, or not UTF-8, is dropped: the classification stands.
		message := boundedMessage(p.ErrorMessage)
		if message == "" {
			message = genericActionFailure
			if p.Type == string(resourcev2.ActionEventUnknown) {
				message = unknownActionOutcome
			}
		}
		v.Error = &resourcev2.ResourceOperationError{Code: p.ErrorCode, Message: message}
	} else if p.ErrorMessage != "" {
		return resourcev2.ActionEvent{}, invalid("action error message without a classification")
	}
	if err := validateActionEventShape(v); err != nil {
		return resourcev2.ActionEvent{}, err
	}
	return v, nil
}

// terminalActionEvent reports whether t ends an action stream.
func terminalActionEvent(t resourcev2.ActionEventType) bool {
	return t == resourcev2.ActionEventComplete || t == resourcev2.ActionEventError ||
		t == resourcev2.ActionEventCancelled || t == resourcev2.ActionEventUnknown
}

// noteActionOutcome records on span an event that fails or cancels the action, and
// returns the class the trace of the stream carries for it: the code of the event's
// error, or CANCELLED for the event that ends a cancelled action. It records nothing,
// and returns "", for every other event.
func noteActionOutcome(span trace.Span, stage string, v resourcev2.ActionEvent) string {
	if v.Error != nil {
		code := resourcev2.ErrorCode(v.Error)
		span.AddEvent("action.provider.error", trace.WithAttributes(
			attribute.String("omniview.error.code", code),
			attribute.String("omniview.action.stage", stage),
		))
		return code
	}
	if v.Type == resourcev2.ActionEventCancelled {
		span.AddEvent("action.cancelled", trace.WithAttributes(attribute.String("omniview.action.stage", stage)))
		return "CANCELLED"
	}
	return ""
}

// validateActionEventShape checks what an event of each type may carry: ready carries
// neither data nor error; progress carries data or a presentation, and no error;
// complete carries no error; error carries an error and no data; cancelled carries
// neither; unknown carries no data. Any other type, the removed output included, is
// refused.
func validateActionEventShape(v resourcev2.ActionEvent) error {
	switch v.Type {
	case resourcev2.ActionEventReady:
		if v.Data != nil || v.Error != nil {
			return invalid("ready event cannot carry data or error")
		}
	case resourcev2.ActionEventProgress:
		if v.Error != nil {
			return invalid("progress event cannot carry error")
		}
		if v.Data == nil && v.Activity == nil {
			return invalid("action data required")
		}
	case resourcev2.ActionEventComplete:
		if v.Error != nil {
			return invalid("complete event cannot carry error")
		}
	case resourcev2.ActionEventError:
		if v.Data != nil {
			return invalid("error event cannot carry data")
		}
		if v.Error == nil {
			return invalid("error event requires an error")
		}
	case resourcev2.ActionEventCancelled:
		if v.Data != nil || v.Error != nil {
			return invalid("cancelled event cannot carry data or error")
		}
	case resourcev2.ActionEventUnknown:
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

// validateActionEventData checks the data of a progress event against the
// progressSchema of the action's descriptor, and the data of a complete event against
// its outputSchema. A descriptor is nil when the action is not described, and data then
// only has to be a valid Value.
func validateActionEventData(descriptor *resourcev2.ActionDescriptor, v resourcev2.ActionEvent) error {
	if v.Data == nil {
		return nil
	}
	if v.Type == resourcev2.ActionEventProgress {
		if descriptor != nil && descriptor.ProgressSchema != nil {
			return resourcev2.ValidateSchemaValue(*descriptor.ProgressSchema, *v.Data)
		}
		return resourcev2.ValidateValue(*v.Data)
	}
	if v.Type == resourcev2.ActionEventComplete {
		return resourcev2.ValidateResolvedActionOutput(descriptor, *v.Data)
	}
	return nil
}
