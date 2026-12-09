package plugin

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// The tests below drive the action protocol of resource v2 (exactly one ready, then
// progress events, then exactly one terminal event, which the SDK sends for a
// producer that left it out) over a real gRPC pair: the SDK's server on one end and
// its client on the other, as a plugin and its host have them.

// scriptedActions is a provider whose actions, on both lanes, run what a test gives
// them.
type scriptedActions struct {
	streamProvider

	descriptors []resourcev2.ActionDescriptor
	stream      func(context.Context, resourcev2.ActionRequest, chan<- resourcev2.ActionEvent) error
	finite      func(context.Context, resourcev2.ActionRequest) (resourcev2.Value, error)
}

func (p *scriptedActions) GetActions(
	context.Context,
	resourcev2.AccessRoute,
	string,
) ([]resourcev2.ActionDescriptor, error) {
	return p.descriptors, nil
}

func (p *scriptedActions) StreamAction(
	ctx context.Context,
	in resourcev2.ActionRequest,
	out chan<- resourcev2.ActionEvent,
) error {
	return p.stream(ctx, in, out)
}

func (p *scriptedActions) Action(ctx context.Context, in resourcev2.ActionRequest) (resourcev2.Value, error) {
	return p.finite(ctx, in)
}

// scriptedStreaming and scriptedFinite describe the one action on each lane.
func scriptedStreaming() resourcev2.ActionDescriptor {
	return resourcev2.ActionDescriptor{
		ID: "stream", Scope: resourcev2.ActionScopeInstance, Streaming: true,
		Cancellation: resourcev2.ActionCancellationStop,
	}
}

func scriptedFinite() resourcev2.ActionDescriptor {
	return resourcev2.ActionDescriptor{
		ID: "finite", Scope: resourcev2.ActionScopeInstance,
		Cancellation: resourcev2.ActionCancellationStop,
	}
}

func scriptedRequest(action, operationID string) resourcev2.ActionRequest {
	in := actionInput()
	in.Action = action
	in.OperationID = operationID
	return in
}

// scriptedPair serves p over a real gRPC pair and returns the host's client.
func scriptedPair(t *testing.T, p *scriptedActions, opts ...grpc.ServerOption) *Client {
	t.Helper()
	s := grpc.NewServer(opts...)
	RegisterServer(s, p)
	return NewClient(pipe(t, s))
}

func readyEvent() resourcev2.ActionEvent {
	return resourcev2.ActionEvent{Type: resourcev2.ActionEventReady}
}

func progressEvent(message string) resourcev2.ActionEvent {
	return resourcev2.ActionEvent{
		Type: resourcev2.ActionEventProgress,
		Data: &resourcev2.Value{Kind: "string", String: message},
	}
}

func completeEvent(message string) resourcev2.ActionEvent {
	return resourcev2.ActionEvent{
		Type: resourcev2.ActionEventComplete,
		Data: &resourcev2.Value{Kind: "string", String: message},
	}
}

// emit sends one event, or returns the context's error when the action was stopped first.
func emit(ctx context.Context, out chan<- resourcev2.ActionEvent, v resourcev2.ActionEvent) error {
	select {
	case out <- v:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// emitAll sends the events in order, and stops at the first that cannot be sent.
func emitAll(ctx context.Context, out chan<- resourcev2.ActionEvent, events ...resourcev2.ActionEvent) error {
	for _, v := range events {
		if err := emit(ctx, out, v); err != nil {
			return err
		}
	}
	return nil
}

func eventTypes(events []resourcev2.ActionEvent) []resourcev2.ActionEventType {
	out := make([]resourcev2.ActionEventType, len(events))
	for i, v := range events {
		out[i] = v.Type
	}
	return out
}

func wireTypes(events []*resourcepb.ActionStreamEvent) []string {
	out := make([]string, len(events))
	for i, v := range events {
		out[i] = v.Type
	}
	return out
}

// liveStream is an action stream the test follows, event by event, while the action runs.
type liveStream struct {
	events chan resourcev2.ActionEvent
	done   chan error
	cancel context.CancelFunc
	// guard bounds a wait that an event ends, so that a broken stream fails the test
	// instead of hanging the run. A test on a fake clock sets it past its longest deadline.
	guard time.Duration
}

func startStream(t *testing.T, c *Client, request resourcev2.ActionRequest) *liveStream {
	t.Helper()
	ctx, cancel := context.WithCancel(acceptedCatalogContext(t.Context(), t, c, request.Route))
	t.Cleanup(cancel)
	l := &liveStream{
		events: make(chan resourcev2.ActionEvent, 32), done: make(chan error, 1), cancel: cancel, guard: scopeWatchGuard,
	}
	go func() { l.done <- c.StreamAction(ctx, request, l.events) }()
	return l
}

// next is the next event of the stream; the stream ending first fails the test.
func (l *liveStream) next(t *testing.T) resourcev2.ActionEvent {
	t.Helper()
	select {
	case v := <-l.events:
		return v
	default:
	}
	select {
	case v := <-l.events:
		return v
	case err := <-l.done:
		select { // The stream forwards its events before it returns.
		case v := <-l.events:
			return v
		default:
		}
		t.Fatalf("the stream ended before the event the test waited for: %v", err)
	case <-time.After(l.guard):
		t.Fatal("the stream sent no event")
	}
	return resourcev2.ActionEvent{}
}

// finish waits for the stream to end, and returns every event the test did not read
// with what the stream returned.
func (l *liveStream) finish(t *testing.T) ([]resourcev2.ActionEvent, error) {
	t.Helper()
	var err error
	select {
	case err = <-l.done:
	case <-time.After(l.guard):
		t.Fatal("the stream did not end")
	}
	var rest []resourcev2.ActionEvent
	for {
		select {
		case v := <-l.events:
			rest = append(rest, v)
		default:
			return rest, err
		}
	}
}

// runStream runs a stream to its end and returns all of its events.
func runStream(t *testing.T, c *Client, request resourcev2.ActionRequest) ([]resourcev2.ActionEvent, error) {
	t.Helper()
	return startStream(t, c, request).finish(t)
}

// rawActionStream opens an action stream the way the client does and reads it as the
// wire carries it: every event, and how the stream ended. Unlike the client it does
// not leave at the terminal event, so what the server does after it is seen.
func rawActionStream(
	t *testing.T,
	c *Client,
	request resourcev2.ActionRequest,
) ([]*resourcepb.ActionStreamEvent, error) {
	t.Helper()
	p, err := resourcev2.ToProtoActionRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(acceptedCatalogContext(t.Context(), t, c, request.Route), scopeWatchGuard)
	defer cancel()
	stream, err := c.openStream(
		ctx, 1, resourcepb.ResourceAncillary_StreamAction_FullMethodName,
		&resourcepb.ActionStreamRequest{Version: resourcev2.WireVersion, Action: p},
	)
	if err != nil {
		t.Fatal(err)
	}
	var events []*resourcepb.ActionStreamEvent
	for {
		event := &resourcepb.ActionStreamEvent{}
		e := &envelope{message: event}
		if err = stream.RecvMsg(e); err != nil {
			if errors.Is(err, io.EOF) {
				return events, nil
			}
			return events, domainError(err)
		}
		if e.err != nil {
			return events, e.err
		}
		events = append(events, event)
	}
}

// wireRecorder is a server interceptor that records what the action streams of a
// server send, and how each of them ended: the server's side of the protocol, seen
// even when the host has gone.
type wireRecorder struct {
	mu     sync.Mutex
	events []*resourcepb.ActionStreamEvent
	ended  chan error
}

func newWireRecorder() *wireRecorder { return &wireRecorder{ended: make(chan error, 8)} }

func (r *wireRecorder) intercept(
	srv any,
	ss grpc.ServerStream,
	info *grpc.StreamServerInfo,
	handler grpc.StreamHandler,
) error {
	if info.FullMethod != resourcepb.ResourceAncillary_StreamAction_FullMethodName {
		return handler(srv, ss)
	}
	err := handler(srv, &recordingStream{ServerStream: ss, recorder: r})
	r.ended <- err
	return err
}

func (r *wireRecorder) sent() []*resourcepb.ActionStreamEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.events)
}

type recordingStream struct {
	grpc.ServerStream

	recorder *wireRecorder
}

func (s *recordingStream) SendMsg(m any) error {
	if err := s.ServerStream.SendMsg(m); err != nil {
		return err
	}
	if event, ok := m.(*resourcepb.ActionStreamEvent); ok {
		s.recorder.mu.Lock()
		s.recorder.events = append(s.recorder.events, proto.Clone(event).(*resourcepb.ActionStreamEvent)) //nolint:errcheck,forcetypeassert // Clone returns the type it was given.
		s.recorder.mu.Unlock()
	}
	return nil
}

// A producer that returns without a terminal event gets the one its return calls
// for: complete for nil, an error event, with its class and its sentence, for an error
// while the producer's context is live.
func TestStreamActionSendsTheTerminalEventTheProducerLeftOut(t *testing.T) {
	for _, tc := range []struct {
		name     string
		returned error
		want     []resourcev2.ActionEventType
		code     string
		sentence string
	}{
		{
			name: "a producer that returns nil completes",
			want: []resourcev2.ActionEventType{
				resourcev2.ActionEventReady, resourcev2.ActionEventProgress, resourcev2.ActionEventComplete,
			},
		},
		{
			name:     "a producer that fails while its context is live fails",
			returned: resourcev2.NewError("UNAVAILABLE", "The cluster is unreachable."),
			want: []resourcev2.ActionEventType{
				resourcev2.ActionEventReady, resourcev2.ActionEventProgress, resourcev2.ActionEventError,
			},
			code:     "UNAVAILABLE",
			sentence: "The cluster is unreachable.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := scriptedPair(t, &scriptedActions{
				descriptors: []resourcev2.ActionDescriptor{scriptedStreaming()},
				stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- resourcev2.ActionEvent) error {
					if err := emitAll(ctx, out, readyEvent(), progressEvent("working")); err != nil {
						return err
					}
					return tc.returned
				},
			})
			events, err := runStream(t, c, scriptedRequest("stream", ""))
			if err != nil {
				t.Fatalf("the stream failed: %v", err)
			}
			if !slices.Equal(eventTypes(events), tc.want) {
				t.Fatalf("events %v, want %v", eventTypes(events), tc.want)
			}
			last := events[len(events)-1]
			if tc.code == "" {
				if last.Data != nil || last.Error != nil {
					t.Fatalf("the SDK's complete carries nothing: %#v", last)
				}
				return
			}
			if last.Error == nil || last.Error.Code != tc.code || last.Error.Message != tc.sentence {
				t.Fatalf("error event %#v, want %s: %q", last.Error, tc.code, tc.sentence)
			}
		})
	}
}

// A producer that sent its terminal event is not sent a second one, whatever it then
// returns, and the stream ends cleanly: the outcome was told once.
func TestStreamActionKeepsTheProducersOwnTerminalEvent(t *testing.T) {
	for _, tc := range []struct {
		name     string
		terminal resourcev2.ActionEvent
		returned error
	}{
		{"complete and nil", completeEvent("done"), nil},
		{"complete and a late error", completeEvent("done"), errors.New("cleanup failed")},
		{"cancelled and a late error", resourcev2.ActionEvent{Type: resourcev2.ActionEventCancelled}, errors.New("stopped")},
		{
			"unknown and nil",
			resourcev2.ActionEvent{
				Type:  resourcev2.ActionEventUnknown,
				Error: &resourcev2.ResourceOperationError{Code: "UNAVAILABLE", Message: "The watch closed three times."},
			},
			nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := scriptedPair(t, &scriptedActions{
				descriptors: []resourcev2.ActionDescriptor{scriptedStreaming()},
				stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- resourcev2.ActionEvent) error {
					if err := emitAll(ctx, out, readyEvent(), tc.terminal); err != nil {
						return err
					}
					return tc.returned
				},
			})
			events, err := rawActionStream(t, c, scriptedRequest("stream", ""))
			if err != nil {
				t.Fatalf("the stream did not end cleanly: %v", err)
			}
			if got, want := wireTypes(events), []string{"ready", string(tc.terminal.Type)}; !slices.Equal(got, want) {
				t.Fatalf("events %v, want %v: the SDK sent a second terminal event", got, want)
			}
		})
	}
}

// A producer whose context ended for a reason that is neither the host's cancel nor
// the deadline (the host closed the stream, the generation retired) is sent no
// terminal event: the stream ends with its status, and the host records an outcome
// it does not know.
func TestStreamActionEndsWithItsStatusWhenTheStreamWasClosed(t *testing.T) {
	recorder := newWireRecorder()
	c := scriptedPair(t, &scriptedActions{
		descriptors: []resourcev2.ActionDescriptor{scriptedStreaming()},
		stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- resourcev2.ActionEvent) error {
			if err := emitAll(ctx, out, readyEvent(), progressEvent("working")); err != nil {
				return err
			}
			<-ctx.Done()
			return ctx.Err()
		},
	}, grpc.StreamInterceptor(recorder.intercept))
	l := startStream(t, c, scriptedRequest("stream", ""))
	l.next(t) // ready
	l.next(t) // progress
	l.cancel()
	end := awaitEvent(t, recorder.ended, "end of the server's stream")
	if got := status.Code(end); got != codes.Canceled {
		t.Fatalf("the stream ended with %v, want its status: Canceled", end)
	}
	if got, want := wireTypes(recorder.sent()), []string{"ready", "progress"}; !slices.Equal(got, want) {
		t.Fatalf("the server sent %v, want %v: no terminal event", got, want)
	}
	if _, err := l.finish(t); testErrorClass(err) != "CANCELLED" {
		t.Fatalf("the host's stream returned %v, want CANCELLED", err)
	}
}

// terminalEvent is the whole synthesis table, in one place: what the SDK sends for a
// producer that returned after ready without a terminal event, by what it returned
// and why its context ended.
func TestTerminalEventTable(t *testing.T) {
	failure := resourcev2.NewError("UNAVAILABLE", "The cluster is unreachable.")
	a := &actionRelay{s: &ancillaryServer{owner: &server{impl: &qualifiedProvider{}}}}
	for _, tc := range []struct {
		name     string
		cause    error
		returned error
		want     resourcev2.ActionEventType // empty: no event, the stream ends with its status
		code     string
		sentence string
	}{
		{"nil, context live", nil, nil, resourcev2.ActionEventComplete, "", ""},
		{"nil, after the cancel", errCancelRequested, nil, resourcev2.ActionEventComplete, "", ""},
		{"nil, after the deadline", errDeadline, nil, resourcev2.ActionEventComplete, "", ""},
		{"nil, stream closed", context.Canceled, nil, resourcev2.ActionEventComplete, "", ""},
		{"an error, after the host's cancel", errCancelRequested, failure, resourcev2.ActionEventCancelled, "", ""},
		{
			"an error, after the deadline", errDeadline, failure,
			resourcev2.ActionEventError, "TIMEOUT", "The action did not finish within its deadline.",
		},
		{"an error, stream closed", context.Canceled, failure, "", "", ""},
		{"an error, generation retired", context.Cause(retiredContext()), failure, "", "", ""},
		{
			"an error, context live", nil, failure,
			resourcev2.ActionEventError, "UNAVAILABLE", "The cluster is unreachable.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a.cause = tc.cause
			event, sent := a.terminalEvent(t.Context(), tc.returned)
			if (tc.want != "") != sent {
				t.Fatalf("sent = %v (%#v), want an event: %v", sent, event, tc.want != "")
			}
			if !sent {
				return
			}
			if event.Type != tc.want {
				t.Fatalf("event %s, want %s", event.Type, tc.want)
			}
			if tc.code == "" {
				if event.Error != nil || event.Data != nil {
					t.Fatalf("event carries %#v, want nothing", event)
				}
				return
			}
			if event.Error == nil || event.Error.Code != tc.code || event.Error.Message != tc.sentence {
				t.Fatalf("error %#v, want %s: %q", event.Error, tc.code, tc.sentence)
			}
		})
	}
}

// retiredContext is a context a plugin's generation ended with a cause of its own.
func retiredContext() context.Context {
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(errors.New("generation retired"))
	return ctx
}

// The producer's last events (what it says on its way out of a cancel or a deadline)
// cross before the terminal event, which only follows its return.
func TestStreamActionRelaysTheLastEventsBeforeTheTerminalOne(t *testing.T) {
	c := scriptedPair(t, &scriptedActions{
		descriptors: []resourcev2.ActionDescriptor{scriptedStreaming()},
		stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- resourcev2.ActionEvent) error {
			if err := emitAll(ctx, out, readyEvent(), progressEvent("working")); err != nil {
				return err
			}
			<-ctx.Done()
			// The action is stopped, not the stream: the relay still reads.
			for _, last := range []string{"stopping", "stopped"} {
				out <- progressEvent(last)
			}
			return ctx.Err()
		},
	})
	l := startStream(t, c, scriptedRequest("stream", "last-events"))
	l.next(t) // ready
	l.next(t) // progress
	if found, err := c.CancelAction(t.Context(), "last-events"); err != nil || !found {
		t.Fatalf("CancelAction found=%v, err=%v", found, err)
	}
	rest, err := l.finish(t)
	if err != nil {
		t.Fatal(err)
	}
	want := []resourcev2.ActionEventType{
		resourcev2.ActionEventProgress, resourcev2.ActionEventProgress, resourcev2.ActionEventCancelled,
	}
	if !slices.Equal(eventTypes(rest), want) {
		t.Fatalf("events %v, want %v", eventTypes(rest), want)
	}
	if rest[0].Data.String != "stopping" || rest[1].Data.String != "stopped" {
		t.Fatalf("the last events changed on the way: %#v", rest)
	}
}

// The producer sends events the protocol does not allow: the server refuses the first
// of them with INVALID_REQUEST, sends nothing more, and ends the stream. A second
// terminal event, and any event after the terminal one, are among them, and so is the
// removed output event.
func TestStreamActionRefusesWhatTheProtocolDoesNotAllow(t *testing.T) {
	data := &resourcev2.Value{Kind: "string", String: "x"}
	failure := &resourcev2.ResourceOperationError{Code: "UNAVAILABLE", Message: "failed"}
	for _, tc := range []struct {
		name   string
		script []resourcev2.ActionEvent
		want   []string // what crossed before the refusal
	}{
		{"a second terminal event", []resourcev2.ActionEvent{
			readyEvent(), completeEvent("done"), {Type: resourcev2.ActionEventError, Error: failure},
		}, []string{"ready", "complete"}},
		{"a second complete event", []resourcev2.ActionEvent{
			readyEvent(), completeEvent("one"), completeEvent("two"),
		}, []string{"ready", "complete"}},
		{"progress after the terminal event", []resourcev2.ActionEvent{
			readyEvent(), {Type: resourcev2.ActionEventCancelled}, progressEvent("late"),
		}, []string{"ready", "cancelled"}},
		{"the removed output event", []resourcev2.ActionEvent{
			readyEvent(), {Type: "output", Data: data},
		}, []string{"ready"}},
		{"an event of no known type", []resourcev2.ActionEvent{
			readyEvent(), {Type: "bogus"},
		}, []string{"ready"}},
		{"an event of no type", []resourcev2.ActionEvent{
			readyEvent(), {},
		}, []string{"ready"}},
		{"a second ready", []resourcev2.ActionEvent{readyEvent(), readyEvent()}, []string{"ready"}},
		{"progress before ready", []resourcev2.ActionEvent{progressEvent("early")}, []string{}},
		{"ready with data", []resourcev2.ActionEvent{{Type: resourcev2.ActionEventReady, Data: data}}, []string{}},
		{"ready with an error", []resourcev2.ActionEvent{
			{Type: resourcev2.ActionEventReady, Error: failure},
		}, []string{}},
		{"progress with nothing to report", []resourcev2.ActionEvent{
			readyEvent(), {Type: resourcev2.ActionEventProgress},
		}, []string{"ready"}},
		{"progress with an error", []resourcev2.ActionEvent{
			readyEvent(), {Type: resourcev2.ActionEventProgress, Data: data, Error: failure},
		}, []string{"ready"}},
		{"complete with an error", []resourcev2.ActionEvent{
			readyEvent(), {Type: resourcev2.ActionEventComplete, Error: failure},
		}, []string{"ready"}},
		{"an error event without an error", []resourcev2.ActionEvent{
			readyEvent(), {Type: resourcev2.ActionEventError},
		}, []string{"ready"}},
		{"an error event with data", []resourcev2.ActionEvent{
			readyEvent(), {Type: resourcev2.ActionEventError, Data: data, Error: failure},
		}, []string{"ready"}},
		{"cancelled with data", []resourcev2.ActionEvent{
			readyEvent(), {Type: resourcev2.ActionEventCancelled, Data: data},
		}, []string{"ready"}},
		{"cancelled with an error", []resourcev2.ActionEvent{
			readyEvent(), {Type: resourcev2.ActionEventCancelled, Error: failure},
		}, []string{"ready"}},
		{"unknown with data", []resourcev2.ActionEvent{
			readyEvent(), {Type: resourcev2.ActionEventUnknown, Data: data},
		}, []string{"ready"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := scriptedPair(t, &scriptedActions{
				descriptors: []resourcev2.ActionDescriptor{scriptedStreaming()},
				stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- resourcev2.ActionEvent) error {
					return emitAll(ctx, out, tc.script...)
				},
			})
			events, err := rawActionStream(t, c, scriptedRequest("stream", ""))
			if resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
				t.Fatalf("the stream ended with %v, want INVALID_REQUEST", err)
			}
			if got := wireTypes(events); !slices.Equal(got, tc.want) {
				t.Fatalf("crossed %v, want %v", got, tc.want)
			}
		})
	}
}

// Progress data is checked against the descriptor's progressSchema, and the
// data of the complete event against its outputSchema, before it leaves the plugin.
func TestStreamActionValidatesEventDataAgainstTheDescriptor(t *testing.T) {
	descriptor := scriptedStreaming()
	descriptor.ProgressSchema = (&resourcev2.Schema{
		Properties: map[string]resourcev2.SchemaProperty{"percent": {Type: resourcev2.SchemaInteger}},
		Required:   []string{"percent"},
	}).Ptr()
	descriptor.OutputSchema = (&resourcev2.Schema{
		Properties: map[string]resourcev2.SchemaProperty{"revision": {Type: resourcev2.SchemaString}},
		Required:   []string{"revision"},
	}).Ptr()
	object := func(key string, v resourcev2.Value) *resourcev2.Value {
		return &resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{key: v}}
	}
	percent := func(v resourcev2.Value) resourcev2.ActionEvent {
		return resourcev2.ActionEvent{Type: resourcev2.ActionEventProgress, Data: object("percent", v)}
	}
	revision := func(v resourcev2.Value) resourcev2.ActionEvent {
		return resourcev2.ActionEvent{Type: resourcev2.ActionEventComplete, Data: object("revision", v)}
	}
	fifty := resourcev2.Value{Kind: "int64", Int: "50"}
	text := resourcev2.Value{Kind: "string", String: "seven"}
	for _, tc := range []struct {
		name   string
		script []resourcev2.ActionEvent
		want   []string
		code   string
	}{
		{"data that meets both schemas", []resourcev2.ActionEvent{
			readyEvent(), percent(fifty), revision(text),
		}, []string{"ready", "progress", "complete"}, ""},
		{"progress that breaks its schema", []resourcev2.ActionEvent{
			readyEvent(), percent(text),
		}, []string{"ready"}, "INVALID_REQUEST"},
		{"a result that breaks its schema", []resourcev2.ActionEvent{
			readyEvent(), revision(fifty),
		}, []string{"ready"}, "INVALID_REQUEST"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := scriptedPair(t, &scriptedActions{
				descriptors: []resourcev2.ActionDescriptor{descriptor},
				stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- resourcev2.ActionEvent) error {
					return emitAll(ctx, out, tc.script...)
				},
			})
			events, err := rawActionStream(t, c, scriptedRequest("stream", ""))
			if resourcev2.ErrorCode(err) != tc.code {
				t.Fatalf("the stream ended with %v, want %q", err, tc.code)
			}
			if got := wireTypes(events); !slices.Equal(got, tc.want) {
				t.Fatalf("crossed %v, want %v", got, tc.want)
			}
		})
	}
}

// What the host reads of a failure is its class and, only for a registered class and a
// sentence that may cross, the provider's sentence. Everything else is masked: the
// provider's text of an unregistered or unclassified error never reaches the wire.
func TestErrorEventSentenceCrossesForARegisteredClassOnly(t *testing.T) {
	const leak = "NATIVE-SECRET"
	for _, tc := range []struct {
		name     string
		failure  error
		code     string
		sentence string // what crosses; empty: the host reads the generic sentence
	}{
		{
			"a registered class", resourcev2.NewError("UNAVAILABLE", "The cluster is unreachable."),
			"UNAVAILABLE", "The cluster is unreachable.",
		},
		{
			"a registered class, title and advice that stay behind",
			&resourcev2.ResourceOperationError{
				Code: "CONFLICT", Title: "Conflict", Message: "The deployment changed.",
				Suggestions: []string{"Reload and try again"},
			},
			"CONFLICT", "The deployment changed.",
		},
		{"a class that is not registered", resourcev2.NewError("HOST_ROOT_GRANT", leak), "INTERNAL", ""},
		{"an error that is not classified", errors.New("token=" + leak), "PROVIDER_ERROR", ""},
		{
			"a sentence over the bound",
			resourcev2.NewError("UNAVAILABLE", strings.Repeat("x", MaxErrorMessageBytes+1)), "UNAVAILABLE", "",
		},
		{"a sentence that is not UTF-8", resourcev2.NewError("UNAVAILABLE", "bad \xff "+leak), "UNAVAILABLE", ""},
	} {
		// The same failure reaches the host whether the producer returns it, and the SDK
		// sends the event, or the producer sends the event itself.
		for _, mode := range []string{"returned", "sent"} {
			var typed *resourcev2.ResourceOperationError
			if !errors.As(tc.failure, &typed) && mode == "sent" {
				continue // An error event carries a classified error only.
			}
			t.Run(tc.name+", "+mode, func(t *testing.T) {
				recorder := newWireRecorder()
				c := scriptedPair(t, &scriptedActions{
					descriptors: []resourcev2.ActionDescriptor{scriptedStreaming()},
					stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- resourcev2.ActionEvent) error {
						if err := emit(ctx, out, readyEvent()); err != nil {
							return err
						}
						if mode == "sent" {
							return emit(ctx, out, resourcev2.ActionEvent{Type: resourcev2.ActionEventError, Error: typed})
						}
						return tc.failure
					},
				}, grpc.StreamInterceptor(recorder.intercept))
				events, err := runStream(t, c, scriptedRequest("stream", ""))
				if err != nil {
					t.Fatal(err)
				}
				last := events[len(events)-1]
				want := tc.sentence
				if want == "" {
					want = genericActionFailure
				}
				if last.Type != resourcev2.ActionEventError || last.Error == nil ||
					last.Error.Code != tc.code || last.Error.Message != want {
					t.Fatalf("the host read %#v, want %s: %q", last.Error, tc.code, want)
				}
				if last.Error.Title != "" || len(last.Error.Suggestions) != 0 {
					t.Fatalf("the title or the advice crossed: %#v", last.Error)
				}
				awaitEvent(t, recorder.ended, "end of the server's stream")
				for _, event := range recorder.sent() {
					raw, err := proto.Marshal(event)
					if err != nil {
						t.Fatal(err)
					}
					if strings.Contains(string(raw), leak) || strings.Contains(string(raw), "Reload and try again") {
						t.Fatalf("masked text reached the wire: %q", raw)
					}
				}
			})
		}
	}
}

// wireActionServer is a plugin that does not use this SDK's server: it sends the
// events a test writes, the way a plugin of another SDK version might.
type wireActionServer struct {
	resourcepb.UnimplementedResourceAncillaryServer

	events []*resourcepb.ActionStreamEvent
}

func (*wireActionServer) Call(
	context.Context,
	*resourcepb.AncillaryRequest,
) (*resourcepb.AncillaryResponse, error) {
	return presentationJSON(
		[]resourcev2.ActionDescriptor{{ID: "test", Scope: resourcev2.ActionScopeInstance, Streaming: true}},
	)
}

func (s *wireActionServer) StreamAction(
	_ *resourcepb.ActionStreamRequest,
	stream resourcepb.ResourceAncillary_StreamActionServer,
) error {
	for _, event := range s.events {
		if err := stream.Send(event); err != nil {
			return err
		}
	}
	return nil
}

func wireEvent(eventType string) *resourcepb.ActionStreamEvent {
	return &resourcepb.ActionStreamEvent{Version: resourcev2.WireVersion, Type: eventType}
}

// What the host's client admits of events a plugin sends: the removed output event and
// malformed events are refused, a sentence that cannot cross is dropped with its
// classification kept, an event without a sentence (a plugin older than them) reads with
// the generic one, and the client leaves at the terminal event.
func TestClientAdmitsTheEventsOfAnyPlugin(t *testing.T) {
	withData := func(eventType string) *resourcepb.ActionStreamEvent {
		event := wireEvent(eventType)
		data, err := resourcev2.ToProtoValue(resourcev2.Value{Kind: "string", String: "x"})
		if err != nil {
			t.Fatal(err)
		}
		event.Data = data
		return event
	}
	failed := func(code, message string) *resourcepb.ActionStreamEvent {
		event := wireEvent("error")
		event.ErrorCode, event.ErrorMessage = code, message
		return event
	}
	unknownWith := func(code string) *resourcepb.ActionStreamEvent {
		event := wireEvent("unknown")
		event.ErrorCode = code
		return event
	}
	for _, tc := range []struct {
		name    string
		sent    []*resourcepb.ActionStreamEvent
		want    []resourcev2.ActionEventType // what the client forwarded
		code    string                       // how the call ended: empty is nil
		message string                       // the sentence of the last forwarded error event
	}{
		{
			"the removed output event", []*resourcepb.ActionStreamEvent{wireEvent("ready"), withData("output")},
			[]resourcev2.ActionEventType{resourcev2.ActionEventReady}, "INVALID_REQUEST", "",
		},
		{
			"an error event with its sentence",
			[]*resourcepb.ActionStreamEvent{wireEvent("ready"), failed("UNAVAILABLE", "The cluster is unreachable.")},
			[]resourcev2.ActionEventType{resourcev2.ActionEventReady, resourcev2.ActionEventError}, "",
			"The cluster is unreachable.",
		},
		{
			"an error event without one",
			[]*resourcepb.ActionStreamEvent{wireEvent("ready"), failed("UNAVAILABLE", "")},
			[]resourcev2.ActionEventType{resourcev2.ActionEventReady, resourcev2.ActionEventError}, "",
			genericActionFailure,
		},
		{
			"an unknown event with a classification and no sentence",
			[]*resourcepb.ActionStreamEvent{wireEvent("ready"), unknownWith("UNAVAILABLE")},
			[]resourcev2.ActionEventType{resourcev2.ActionEventReady, resourcev2.ActionEventUnknown}, "",
			unknownActionOutcome,
		},
		{
			"an error event whose sentence is over the bound",
			[]*resourcepb.ActionStreamEvent{
				wireEvent("ready"), failed("UNAVAILABLE", strings.Repeat("x", MaxErrorMessageBytes+1)),
			},
			[]resourcev2.ActionEventType{resourcev2.ActionEventReady, resourcev2.ActionEventError}, "",
			genericActionFailure,
		},
		{
			"a sentence without a classification",
			[]*resourcepb.ActionStreamEvent{wireEvent("ready"), failed("", "The cluster is unreachable.")},
			[]resourcev2.ActionEventType{resourcev2.ActionEventReady}, "INVALID_REQUEST", "",
		},
		{
			"an error event that carries no error", []*resourcepb.ActionStreamEvent{wireEvent("ready"), wireEvent("error")},
			[]resourcev2.ActionEventType{resourcev2.ActionEventReady}, "INVALID_REQUEST", "",
		},
		{
			"progress without data or a presentation",
			[]*resourcepb.ActionStreamEvent{wireEvent("ready"), wireEvent("progress")},
			[]resourcev2.ActionEventType{resourcev2.ActionEventReady}, "INVALID_REQUEST", "",
		},
		{
			"an event of no known type", []*resourcepb.ActionStreamEvent{wireEvent("ready"), wireEvent("bogus")},
			[]resourcev2.ActionEventType{resourcev2.ActionEventReady}, "INVALID_REQUEST", "",
		},
		{
			"cancelled with data", []*resourcepb.ActionStreamEvent{wireEvent("ready"), withData("cancelled")},
			[]resourcev2.ActionEventType{resourcev2.ActionEventReady}, "INVALID_REQUEST", "",
		},
		{
			"the stream is left at the terminal event",
			[]*resourcepb.ActionStreamEvent{wireEvent("ready"), withData("complete"), wireEvent("bogus")},
			[]resourcev2.ActionEventType{resourcev2.ActionEventReady, resourcev2.ActionEventComplete}, "", "",
		},
		{
			"a stream of a plugin that sends no terminal event",
			[]*resourcepb.ActionStreamEvent{wireEvent("ready"), withData("progress")},
			[]resourcev2.ActionEventType{resourcev2.ActionEventReady, resourcev2.ActionEventProgress}, "", "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := grpc.NewServer()
			resourcepb.RegisterResourceProviderServer(s, &actionCatalogServer{})
			resourcepb.RegisterResourceAncillaryServer(s, &wireActionServer{events: tc.sent})
			c := NewClient(pipe(t, s))
			events, err := runStream(t, c, actionInput())
			if resourcev2.ErrorCode(err) != tc.code {
				t.Fatalf("the call ended with %v, want %q", err, tc.code)
			}
			if !slices.Equal(eventTypes(events), tc.want) {
				t.Fatalf("forwarded %v, want %v", eventTypes(events), tc.want)
			}
			if tc.message != "" {
				if last := events[len(events)-1]; last.Error == nil || last.Error.Message != tc.message {
					t.Fatalf("the host read %#v, want the sentence %q", last.Error, tc.message)
				}
			}
		})
	}
}
