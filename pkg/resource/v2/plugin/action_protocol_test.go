package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/internal/actionoutcome"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// These tests drive the resource v2 action protocol over a real gRPC pair: exactly
// one ready event, then progress and affected events, then one terminal event.

// scriptedActions is a provider whose actions, on both lanes, run what a test gives
// them.
type scriptedActions struct {
	streamProvider

	descriptors []sdkaction.Descriptor
	stream      func(context.Context, resourcev2.ActionRequest, chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]) error
	finite      func(context.Context, resourcev2.ActionRequest) (resourcev2.Value, error)
}

func (p *scriptedActions) GetActions(
	context.Context,
	resourcev2.AccessRoute,
	string,
) ([]sdkaction.Descriptor, error) {
	return p.descriptors, nil
}

func (p *scriptedActions) StreamAction(
	ctx context.Context,
	in resourcev2.ActionRequest,
	out chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation],
) error {
	return p.stream(ctx, in, out)
}

func (p *scriptedActions) Action(ctx context.Context, in resourcev2.ActionRequest) (resourcev2.Value, error) {
	return p.finite(ctx, in)
}

// scriptedStreaming and scriptedFinite describe the one action on each lane.
func scriptedStreaming() sdkaction.Descriptor {
	return sdkaction.Descriptor{
		ID: "stream", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectRead, Streaming: true,
		Cancellation: sdkaction.CancellationStop,
	}
}

func scriptedFinite() sdkaction.Descriptor {
	return sdkaction.Descriptor{
		ID: "finite", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectRead,
		Cancellation: sdkaction.CancellationStop,
	}
}

func scriptedRequest(action, operationID string) resourcev2.ActionRequest {
	in := actionInput()
	in.Action = action
	in.OperationID = operationID
	return in
}

// scriptedPair serves p over a real gRPC pair and returns the host's client.
func scriptedPair(t testing.TB, p *scriptedActions, opts ...grpc.ServerOption) *Client {
	t.Helper()
	s := grpc.NewServer(opts...)
	RegisterServer(s, p)
	return NewClient(pipe(t, s))
}

func readyEvent() sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation] {
	return sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{Type: sdkaction.EventReady}
}

func progressEvent(message string) sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation] {
	return sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{
		Type: sdkaction.EventProgress,
		Data: &resourcev2.Value{Kind: "string", String: message},
	}
}

func completeEvent(message string) sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation] {
	return sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{
		Type: sdkaction.EventComplete,
		Data: &resourcev2.Value{Kind: "string", String: message},
	}
}

type receiptTestEvent = sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]

func affectedEvent(sequence uint32, id, disposition string) receiptTestEvent {
	return receiptTestEvent{
		Type: sdkaction.EventAffected,
		Affected: &sdkaction.AffectedFrame{
			Sequence: sequence,
			Resources: []sdkaction.AffectedResource{{
				Type:        "pods",
				Scope:       []sdkaction.AffectedScope{{Dimension: "namespace", Value: "default"}},
				ID:          id,
				Incarnation: "uid-" + id,
				Disposition: disposition,
			}},
		},
	}
}

func affectedWatermark(sequence uint32) receiptTestEvent {
	return receiptTestEvent{
		Type: sdkaction.EventAffected,
		Affected: &sdkaction.AffectedFrame{
			Sequence: sequence, Resources: []sdkaction.AffectedResource{}, Final: true,
		},
	}
}

// emit sends one event, or returns the context's error when the action was stopped first.
func emit(ctx context.Context, out chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation], v sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]) error {
	select {
	case out <- v:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// emitAll sends the events in order, and stops at the first that cannot be sent.
func emitAll(ctx context.Context, out chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation], events ...sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]) error {
	for _, v := range events {
		if err := emit(ctx, out, v); err != nil {
			return err
		}
	}
	return nil
}

func eventTypes(events []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]) []sdkaction.EventType {
	out := make([]sdkaction.EventType, len(events))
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
	events chan sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]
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
		events: make(chan sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation], 32), done: make(chan error, 1), cancel: cancel, guard: scopeWatchGuard,
	}
	go func() { l.done <- c.StreamAction(ctx, request, l.events) }()
	return l
}

// next is the next event of the stream; the stream ending first fails the test.
func (l *liveStream) next(t *testing.T) sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation] {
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
	return sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{}
}

// finish waits for the stream to end, and returns every event the test did not read
// with what the stream returned.
func (l *liveStream) finish(t *testing.T) ([]sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation], error) {
	t.Helper()
	var err error
	select {
	case err = <-l.done:
	case <-time.After(l.guard):
		t.Fatal("the stream did not end")
	}
	var rest []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]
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
func runStream(t *testing.T, c *Client, request resourcev2.ActionRequest) ([]sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation], error) {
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
		&resourcepb.ActionStreamRequest{Version: contract.ResourceWire, Action: p},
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

func TestActionReceiptsCrossBothStreamLanes(t *testing.T) {
	descriptor := preparedDescriptor(sdkaction.ScopeInstance, true)
	data := preparedValue()
	presentation := &resourcev2.ActivityPresentation{Title: "Working"}
	script := func(id string) []receiptTestEvent {
		return []receiptTestEvent{
			readyEvent(),
			affectedEvent(1, id+"-first", sdkaction.DispositionAccepted),
			{Type: sdkaction.EventProgress, Data: &data, Activity: presentation},
			affectedEvent(2, id+"-second", sdkaction.DispositionUncertain),
			affectedWatermark(3),
			{Type: sdkaction.EventProgress, Data: &data},
			{Type: sdkaction.EventComplete, Data: &data},
		}
	}
	resumeOrdinary := make(chan struct{})
	c := scriptedPair(t, &scriptedActions{
		descriptors: []sdkaction.Descriptor{descriptor},
		stream: func(ctx context.Context, in resourcev2.ActionRequest, out chan<- receiptTestEvent) error {
			if in.OperationID != "" {
				return emitAll(ctx, out, script("prepared")...)
			}
			events := script("ordinary")
			if err := emitAll(ctx, out, events[:2]...); err != nil {
				return err
			}
			select {
			case <-resumeOrdinary:
				return emitAll(ctx, out, events[2:]...)
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	})
	in, _ := preparedRequest(descriptor)
	ordinary := startStream(t, c, in)
	prefix := []receiptTestEvent{ordinary.next(t), ordinary.next(t)}
	wantOrdinary := script("ordinary")
	if !reflect.DeepEqual(prefix, wantOrdinary[:2]) {
		t.Fatalf("ordinary prefix = %#v, want %#v", prefix, wantOrdinary[:2])
	}

	// Finish another stream while the ordinary stream still holds its first frame.
	base, cancel := context.WithTimeout(t.Context(), scopeWatchGuard)
	defer cancel()
	ctx, in, typ := discoverPreparedAction(t, base, c, descriptor)
	wantPrepared := script("prepared")
	out := make(chan receiptTestEvent, len(wantPrepared)+1)
	if err := c.StreamActionPrepared(ctx, in, typ, out); err != nil {
		t.Fatal(err)
	}
	gotPrepared := make([]receiptTestEvent, 0, len(out))
	for len(out) > 0 {
		gotPrepared = append(gotPrepared, <-out)
	}
	if !reflect.DeepEqual(gotPrepared, wantPrepared) {
		t.Fatalf("prepared stream = %#v, want %#v", gotPrepared, wantPrepared)
	}

	close(resumeOrdinary)
	gotOrdinary, err := ordinary.finish(t)
	if err != nil || !reflect.DeepEqual(gotOrdinary, wantOrdinary[2:]) {
		t.Fatalf("rest of ordinary stream = %#v, %v, want %#v", gotOrdinary, err, wantOrdinary[2:])
	}
}

func TestStreamActionKeepsAffectedPrefixOnFailureAndCancel(t *testing.T) {
	for _, mode := range []string{"failure", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			first := affectedEvent(1, "first", sdkaction.DispositionAccepted)
			late := affectedEvent(2, "second", sdkaction.DispositionUncertain)
			c := scriptedPair(t, &scriptedActions{
				descriptors: []sdkaction.Descriptor{scriptedStreaming()},
				stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- receiptTestEvent) error {
					if err := emitAll(ctx, out, readyEvent(), first); err != nil {
						return err
					}
					if mode == "failure" {
						return resourcev2.NewError("UNAVAILABLE", "The cluster is unreachable.")
					}
					<-ctx.Done()
					// CancelAction ends the operation, not delivery of the remaining evidence.
					delivery, cancel := context.WithTimeout(context.WithoutCancel(ctx), scopeWatchGuard)
					defer cancel()
					if err := emit(delivery, out, late); err != nil {
						return err
					}
					return ctx.Err()
				},
			})
			stream := startStream(t, c, scriptedRequest("stream", mode))
			var prefix []receiptTestEvent
			want := []receiptTestEvent{readyEvent(), first}
			if mode == "cancel" {
				prefix = []receiptTestEvent{stream.next(t), stream.next(t)}
				ctx, cancel := context.WithTimeout(t.Context(), scopeWatchGuard)
				defer cancel()
				if found, err := c.CancelAction(ctx, mode); err != nil || !found {
					t.Fatalf("CancelAction found=%v, err=%v", found, err)
				}
				want = append(want, late, receiptTestEvent{Type: sdkaction.EventCancelled})
			} else {
				want = append(want, receiptTestEvent{
					Type:  sdkaction.EventUnknown,
					Error: &resourcev2.ResourceOperationError{Code: "UNAVAILABLE", Message: "The cluster is unreachable."},
				})
			}
			rest, err := stream.finish(t)
			if got := append(prefix, rest...); err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("%s stream = %#v, %v, want %#v", mode, got, err, want)
			}
		})
	}
}

func TestStreamActionSuppressesOnlyValidatedAffectedFrames(t *testing.T) {
	oversize := affectedEvent(2, "extra", sdkaction.DispositionAccepted)
	extra := oversize.Affected.Resources[0]
	oversize.Affected.Resources = make([]sdkaction.AffectedResource, sdkaction.MaxAffectedResources+1)
	for i := range oversize.Affected.Resources {
		extra.ID = strconv.Itoa(i)
		oversize.Affected.Resources[i] = extra
	}
	for _, tc := range []struct {
		name string
		last receiptTestEvent
		want []string
		code string
	}{
		{"valid", affectedWatermark(2), []string{"ready", "progress", "complete"}, ""},
		{"sequence_gap", affectedWatermark(3), []string{"ready"}, "INVALID_REQUEST"},
		{"invalid_utf8", affectedEvent(2, "bad\xff", sdkaction.DispositionAccepted), []string{"ready"}, "INVALID_REQUEST"},
		{"oversize", oversize, []string{"ready"}, "RESOURCE_LIMIT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := scriptedPair(t, &scriptedActions{
				descriptors: []sdkaction.Descriptor{scriptedStreaming()},
				stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- receiptTestEvent) error {
					return emitAll(ctx, out, readyEvent(), affectedEvent(1, "first", sdkaction.DispositionAccepted),
						tc.last, progressEvent("working"), completeEvent("done"))
				},
			})
			in := scriptedRequest("stream", "")
			request, err := resourcev2.ToProtoActionRequest(in)
			if err != nil {
				t.Fatal(err)
			}
			base, cancel := context.WithTimeout(t.Context(), scopeWatchGuard)
			defer cancel()
			ctx, err := outgoingSession(acceptedCatalogContext(base, t, c, in.Route))
			if err != nil {
				t.Fatal(err)
			}
			// The raw stub sends no extension announcement.
			legacy := resourcepb.NewResourceAncillaryClient(c.conn)
			stream, err := legacy.StreamAction(ctx,
				&resourcepb.ActionStreamRequest{Version: contract.ResourceWire, Action: request})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for {
				event, err := stream.Recv()
				if err != nil {
					if errors.Is(err, io.EOF) && tc.code == "" {
						break
					}
					if tc.code == "" || resourcev2.ErrorCode(domainError(err)) != tc.code {
						t.Fatalf("legacy stream ended with %v, want %q", err, tc.code)
					}
					break
				}
				if len(event.AffectedJson) != 0 {
					t.Fatal("affected payload crossed to an unannounced peer")
				}
				got = append(got, event.Type)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("legacy stream events = %v, want %v", got, tc.want)
			}
		})
	}
}

// A producer that returns without a terminal event gets the one its return calls
// for: complete for nil, an error event, with its class and its sentence, for an error
// while the producer's context is live.
func TestStreamActionSendsTheTerminalEventTheProducerLeftOut(t *testing.T) {
	for _, tc := range []struct {
		name     string
		returned error
		want     []sdkaction.EventType
		code     string
		sentence string
	}{
		{
			name: "a producer that returns nil completes",
			want: []sdkaction.EventType{
				sdkaction.EventReady, sdkaction.EventProgress, sdkaction.EventComplete,
			},
		},
		{
			name:     "a producer that fails while its context is live fails",
			returned: resourcev2.NewError("UNAVAILABLE", "The cluster is unreachable."),
			want: []sdkaction.EventType{
				sdkaction.EventReady, sdkaction.EventProgress, sdkaction.EventUnknown,
			},
			code:     "UNAVAILABLE",
			sentence: "The cluster is unreachable.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := scriptedPair(t, &scriptedActions{
				descriptors: []sdkaction.Descriptor{scriptedStreaming()},
				stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]) error {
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
		terminal sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]
		returned error
	}{
		{"complete and nil", completeEvent("done"), nil},
		{"complete and a late error", completeEvent("done"), errors.New("cleanup failed")},
		{"cancelled and a late error", sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{Type: sdkaction.EventCancelled}, errors.New("stopped")},
		{
			"unknown and nil",
			sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{
				Type:  sdkaction.EventUnknown,
				Error: &resourcev2.ResourceOperationError{Code: "UNAVAILABLE", Message: "The watch closed three times."},
			},
			nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := scriptedPair(t, &scriptedActions{
				descriptors: []sdkaction.Descriptor{scriptedStreaming()},
				stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]) error {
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

// Closing the stream while the receiver is blocked must stop the producer and
// return a transport cancellation, not announce a native action outcome.
func TestStreamActionEndsWithItsStatusWhenTheStreamWasClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		recorder := newWireRecorder()
		descriptor := scriptedStreaming()
		descriptor.Effect = sdkaction.EffectWrite
		var executions atomic.Int32
		var producerCancelled atomic.Bool
		c := scriptedPair(t, &scriptedActions{
			descriptors: []sdkaction.Descriptor{descriptor},
			stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- receiptTestEvent) error {
				executions.Add(1)
				if err := emitAll(ctx, out, readyEvent(), progressEvent("working")); err != nil {
					return err
				}
				<-ctx.Done()
				err := ctx.Err()
				producerCancelled.Store(errors.Is(err, context.Canceled))
				return err
			},
		}, grpc.StreamInterceptor(recorder.intercept))
		in := scriptedRequest(descriptor.ID, "")
		ctx, cancel := context.WithCancel(acceptedCatalogContext(t.Context(), t, c, in.Route))
		out := make(chan receiptTestEvent)
		done := make(chan error, 1)
		go func() {
			done <- c.StreamAction(ctx, in, out)
			close(out)
		}()
		defer func() {
			cancel()
			for range out {
				// Release a blocked send if the cancellation assertion fails.
			}
		}()
		if event := awaitEvent(t, out, "action readiness"); event.Type != sdkaction.EventReady {
			t.Fatalf("first event = %s, want ready", event.Type)
		}

		// Do not receive again. The RPC has sent progress, but StreamAction
		// cannot deliver it to the unbuffered receiver.
		synctest.Wait()
		want := []string{"ready", "progress"}
		if got := wireTypes(recorder.sent()); !slices.Equal(got, want) {
			t.Fatalf("wire events before cancellation = %v, want %v", got, want)
		}
		select {
		case err := <-done:
			t.Fatalf("StreamAction returned before cancellation: %v", err)
		default:
		}

		cancel()
		if err := awaitEvent(t, done, "the client's cancellation"); testErrorClass(err) != "CANCELLED" {
			t.Fatalf("StreamAction returned %v, want CANCELLED", err)
		}
		if err := awaitEvent(t, recorder.ended, "end of the server's stream"); status.Code(err) != codes.Canceled {
			t.Fatalf("server stream ended with %v, want Canceled", err)
		}
		if !producerCancelled.Load() {
			t.Fatal("the server did not cancel the running producer")
		}
		if got := wireTypes(recorder.sent()); !slices.Equal(got, want) {
			t.Fatalf("wire events after cancellation = %v, want %v without a terminal event", got, want)
		}
		if got := executions.Load(); got != 1 {
			t.Fatalf("native action executed %d times, want 1", got)
		}
	})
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
		want     sdkaction.EventType // empty: no event, the stream ends with its status
		code     string
		sentence string
	}{
		{"nil, context live", nil, nil, sdkaction.EventComplete, "", ""},
		{"nil, after the cancel", errCancelRequested, nil, sdkaction.EventComplete, "", ""},
		{"nil, after the deadline", errDeadline, nil, sdkaction.EventComplete, "", ""},
		{"nil, stream closed", context.Canceled, nil, sdkaction.EventComplete, "", ""},
		{"an error, after the host's cancel", errCancelRequested, failure, sdkaction.EventCancelled, "", ""},
		{
			"an error, after the deadline", errDeadline, failure,
			sdkaction.EventUnknown, "TIMEOUT", "The action did not finish within its deadline.",
		},
		{
			"a proven refusal, after the deadline", errDeadline, resourcev2.WriteRefused(failure),
			sdkaction.EventError, "TIMEOUT", "The action did not finish within its deadline.",
		},
		// The run said that it wrote to a resource: its proof no longer counts, and a deadline says nothing of the rest.
		{
			"a proof after a named resource, after the deadline", errDeadline, resourcev2.WriteRefused(failure),
			sdkaction.EventUnknown, "TIMEOUT", "The action did not finish within its deadline.",
		},
		// Without the proof the class is all there is: it does not say how the run ended.
		{
			"a proof after a named resource, context live", nil, resourcev2.WriteRefused(failure),
			sdkaction.EventUnknown, "UNAVAILABLE", "The cluster is unreachable.",
		},
		{"an error, stream closed", context.Canceled, failure, "", "", ""},
		{"an error, generation retired", context.Cause(retiredContext()), failure, "", "", ""},
		{
			"an error, context live", nil, failure,
			sdkaction.EventUnknown, "UNAVAILABLE", "The cluster is unreachable.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a.cause, a.sequence.named = tc.cause, strings.HasPrefix(tc.name, "a proof after a named resource")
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
			proven := tc.want == sdkaction.EventError && resourcev2.IsWriteRefused(tc.returned)
			if got := resourcev2.IsWriteRefused(event.Error); got != proven {
				t.Errorf("proven = %v, want %v", got, proven)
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
		descriptors: []sdkaction.Descriptor{scriptedStreaming()},
		stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]) error {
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
	want := []sdkaction.EventType{
		sdkaction.EventProgress, sdkaction.EventProgress, sdkaction.EventCancelled,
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
	firstAffected := affectedEvent(1, "first", sdkaction.DispositionAccepted)
	lateAffected := affectedEvent(3, "late", sdkaction.DispositionUncertain)
	for _, tc := range []struct {
		name   string
		script []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]
		want   []string // what crossed before the refusal
	}{
		{"a second terminal event", []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{
			readyEvent(), completeEvent("done"), {Type: sdkaction.EventError, Error: failure},
		}, []string{"ready", "complete"}},
		{"a second complete event", []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{
			readyEvent(), completeEvent("one"), completeEvent("two"),
		}, []string{"ready", "complete"}},
		{"progress after the terminal event", []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{
			readyEvent(), {Type: sdkaction.EventCancelled}, progressEvent("late"),
		}, []string{"ready", "cancelled"}},
		{"the removed output event", []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{
			readyEvent(), {Type: "output", Data: data},
		}, []string{"ready"}},
		{"an event of no known type", []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{
			readyEvent(), {Type: "bogus"},
		}, []string{"ready"}},
		{"an event of no type", []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{
			readyEvent(), {},
		}, []string{"ready"}},
		{"a second ready", []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{readyEvent(), readyEvent()}, []string{"ready"}},
		{"progress before ready", []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{progressEvent("early")}, []string{}},
		{"ready with data", []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{{Type: sdkaction.EventReady, Data: data}}, []string{}},
		{"ready with an error", []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{
			{Type: sdkaction.EventReady, Error: failure},
		}, []string{}},
		{"progress with nothing to report", []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{
			readyEvent(), {Type: sdkaction.EventProgress},
		}, []string{"ready"}},
		{"progress with an error", []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{
			readyEvent(), {Type: sdkaction.EventProgress, Data: data, Error: failure},
		}, []string{"ready"}},
		{"complete with an error", []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{
			readyEvent(), {Type: sdkaction.EventComplete, Error: failure},
		}, []string{"ready"}},
		{"an error event without an error", []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{
			readyEvent(), {Type: sdkaction.EventError},
		}, []string{"ready"}},
		{"an error event with data", []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{
			readyEvent(), {Type: sdkaction.EventError, Data: data, Error: failure},
		}, []string{"ready"}},
		{"cancelled with data", []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{
			readyEvent(), {Type: sdkaction.EventCancelled, Data: data},
		}, []string{"ready"}},
		{"cancelled with an error", []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{
			readyEvent(), {Type: sdkaction.EventCancelled, Error: failure},
		}, []string{"ready"}},
		{"unknown with data", []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{
			readyEvent(), {Type: sdkaction.EventUnknown, Data: data},
		}, []string{"ready"}},
		{"affected before ready", []receiptTestEvent{firstAffected}, nil},
		{"affected after terminal", []receiptTestEvent{readyEvent(), completeEvent("done"), firstAffected}, []string{"ready", "complete"}},
		{"affected without a frame", []receiptTestEvent{readyEvent(), {Type: sdkaction.EventAffected}}, []string{"ready"}},
		{"affected with data", []receiptTestEvent{readyEvent(), {Type: sdkaction.EventAffected, Affected: firstAffected.Affected, Data: data}}, []string{"ready"}},
		{"affected with an error", []receiptTestEvent{readyEvent(), {Type: sdkaction.EventAffected, Affected: firstAffected.Affected, Error: failure}}, []string{"ready"}},
		{"affected with a presentation", []receiptTestEvent{
			readyEvent(), {Type: sdkaction.EventAffected, Affected: firstAffected.Affected, Activity: &resourcev2.ActivityPresentation{Title: "Working"}},
		}, []string{"ready"}},
		{"terminal carrying a frame", []receiptTestEvent{readyEvent(), {Type: sdkaction.EventComplete, Affected: firstAffected.Affected}}, []string{"ready"}},
		{"invalid affected identity", []receiptTestEvent{readyEvent(), affectedEvent(1, "first", "not-a-disposition")}, []string{"ready"}},
		{"repeated affected sequence", []receiptTestEvent{readyEvent(), firstAffected, firstAffected}, []string{"ready", "affected"}},
		{"affected after final watermark", []receiptTestEvent{
			readyEvent(), firstAffected, affectedWatermark(2), lateAffected,
		}, []string{"ready", "affected", "affected"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := scriptedPair(t, &scriptedActions{
				descriptors: []sdkaction.Descriptor{scriptedStreaming()},
				stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]) error {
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

// The server validates event data before sending it, and a client with a pinned
// descriptor checks the same progress and output constraints before forwarding it.
func TestStreamActionValidatesEventDataAgainstTheDescriptor(t *testing.T) {
	descriptor := scriptedStreaming()
	descriptor.ProgressSchema = (&sdkaction.Schema{
		Properties: map[string]sdkaction.SchemaProperty{"percent": {Type: sdkaction.SchemaInteger}},
		Required:   []string{"percent"},
	}).Ptr()
	descriptor.OutputSchema = (&sdkaction.Schema{
		Properties: map[string]sdkaction.SchemaProperty{"revision": {Type: sdkaction.SchemaString}},
		Required:   []string{"revision"},
	}).Ptr()
	object := func(key string, v resourcev2.Value) *resourcev2.Value {
		return &resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{key: v}}
	}
	percent := func(v resourcev2.Value) sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation] {
		return sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{Type: sdkaction.EventProgress, Data: object("percent", v)}
	}
	revision := func(v resourcev2.Value) sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation] {
		return sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{Type: sdkaction.EventComplete, Data: object("revision", v)}
	}
	fifty := resourcev2.Value{Kind: "int64", Int: "50"}
	ninety := resourcev2.Value{Kind: "int64", Int: "90"}
	text := resourcev2.Value{Kind: "string", String: "seven"}
	for _, tc := range []struct {
		name   string
		script []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]
		want   []string
		code   string
	}{
		{"data that meets both schemas", []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{
			readyEvent(), percent(fifty), percent(ninety), revision(text),
		}, []string{"ready", "progress", "progress", "complete"}, ""},
		{"later progress that breaks its schema", []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{
			readyEvent(), percent(fifty), percent(text),
		}, []string{"ready", "progress"}, "INVALID_REQUEST"},
		{"a result that breaks its schema", []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{
			readyEvent(), percent(fifty), revision(fifty),
		}, []string{"ready", "progress"}, "INVALID_REQUEST"},
		{"completion without data", []sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{
			readyEvent(), percent(fifty), {Type: sdkaction.EventComplete},
		}, []string{"ready", "progress", "complete"}, ""},
	} {
		t.Run(tc.name+"/server", func(t *testing.T) {
			c := scriptedPair(t, &scriptedActions{
				descriptors: []sdkaction.Descriptor{descriptor},
				stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]) error {
					return emitAll(ctx, out, tc.script...)
				},
			})
			events, err := rawActionStream(t, c, scriptedRequest(descriptor.ID, ""))
			if resourcev2.ErrorCode(err) != tc.code {
				t.Fatalf("the stream ended with %v, want %q", err, tc.code)
			}
			if got := wireTypes(events); !slices.Equal(got, tc.want) {
				t.Fatalf("crossed %v, want %v", got, tc.want)
			}
		})
		t.Run(tc.name+"/client", func(t *testing.T) {
			wire := make([]*resourcepb.ActionStreamEvent, len(tc.script))
			for i, event := range tc.script {
				p := wireEvent(string(event.Type))
				if event.Data != nil {
					data, err := resourcev2.ToProtoValue(*event.Data)
					if err != nil {
						t.Fatal(err)
					}
					p.Data = data
				}
				wire[i] = p
			}
			s := grpc.NewServer()
			resourcepb.RegisterResourceProviderServer(s, &actionCatalogServer{})
			resourcepb.RegisterResourceAncillaryServer(s, &wireActionServer{descriptor: descriptor, events: wire})
			request := scriptedRequest(descriptor.ID, "")
			request.ExpectedDescriptor = &descriptor
			events, err := runStream(t, NewClient(pipe(t, s)), request)
			if resourcev2.ErrorCode(err) != tc.code {
				t.Fatalf("the stream ended with %v, want %q", err, tc.code)
			}
			got := eventTypes(events)
			if !slices.EqualFunc(got, tc.want, func(kind sdkaction.EventType, want string) bool { return string(kind) == want }) {
				t.Fatalf("forwarded %v, want %v", got, tc.want)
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
					descriptors: []sdkaction.Descriptor{scriptedStreaming()},
					stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]) error {
						if err := emit(ctx, out, readyEvent()); err != nil {
							return err
						}
						if mode == "sent" {
							return emit(ctx, out, sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]{Type: sdkaction.EventError, Error: typed})
						}
						return tc.failure
					},
				}, grpc.StreamInterceptor(recorder.intercept))
				events, err := runStream(t, c, scriptedRequest("stream", ""))
				if err != nil {
					t.Fatal(err)
				}
				last := events[len(events)-1]
				// What the producer returned, but for a class that names a refusal, ends as unknown.
				typ, generic := sdkaction.EventError, genericActionFailure
				if mode == "returned" && tc.code != "CONFLICT" {
					typ, generic = sdkaction.EventUnknown, "action outcome is not known"
				}
				want := tc.sentence
				if want == "" {
					want = generic
				}
				if last.Type != typ || last.Error == nil ||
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

func TestServerFencesExpectedActionDescriptors(t *testing.T) {
	var dispatched atomic.Int32
	finite, streaming := scriptedFinite(), scriptedStreaming()
	c := scriptedPair(t, &scriptedActions{
		descriptors: []sdkaction.Descriptor{finite, streaming},
		finite: func(context.Context, resourcev2.ActionRequest) (resourcev2.Value, error) {
			dispatched.Add(1)
			return resourcev2.Value{Kind: "null"}, nil
		},
		stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]) error {
			dispatched.Add(1)
			return emit(ctx, out, readyEvent())
		},
	})
	for _, descriptor := range []sdkaction.Descriptor{finite, streaming} {
		// Bypass client-side resolution: the server must catch the stale pin itself.
		descriptor.Effect = sdkaction.EffectWrite
		in := scriptedRequest(descriptor.ID, "")
		in.ExpectedDescriptor = &descriptor
		if descriptor.Streaming {
			events, err := rawActionStream(t, c, in)
			if resourcev2.ErrorCode(err) != "RESET_REQUIRED" || len(events) != 0 {
				t.Fatalf("stale streaming pin produced %v, %v", events, err)
			}
			continue
		}
		wire, err := resourcev2.ToProtoActionRequest(in)
		if err != nil {
			t.Fatal(err)
		}
		ctx := acceptedCatalogContext(t.Context(), t, c, in.Route)
		request := &resourcepb.Request{Operation: &resourcepb.Request_Action{Action: wire}}
		if _, err = c.call(ctx, request); resourcev2.ErrorCode(err) != "RESET_REQUIRED" {
			t.Fatalf("stale finite pin was not refused: %v", err)
		}
		wire.ExpectedDescriptorJson = []byte(`{"id":"finite","scope":"instance","streaming":false,"effect":"read","dangerous":false}`)
		if _, err = c.call(ctx, request); resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
			t.Fatalf("legacy expected descriptor was not refused: %v", err)
		}
	}
	if got := dispatched.Load(); got != 0 {
		t.Fatalf("invalid or stale descriptor dispatched %d times", got)
	}
}

// wireActionServer is a plugin that does not use this SDK's server: it sends the
// events a test writes so the client must enforce the protocol itself.
type wireActionServer struct {
	resourcepb.UnimplementedResourceAncillaryServer

	descriptor sdkaction.Descriptor
	events     []*resourcepb.ActionStreamEvent
}

func (s *wireActionServer) Call(
	context.Context,
	*resourcepb.AncillaryRequest,
) (*resourcepb.AncillaryResponse, error) {
	return encodePresentationJSON([]sdkaction.Descriptor{s.descriptor})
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
	return &resourcepb.ActionStreamEvent{Version: contract.ResourceWire, Type: eventType}
}

func TestClientRejectsUntrustedAffectedFrames(t *testing.T) {
	wireFrame := func(v receiptTestEvent) *resourcepb.ActionStreamEvent {
		t.Helper()
		p := wireEvent("affected")
		var err error
		p.AffectedJson, err = json.Marshal(v.Affected)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	ready, complete := wireEvent("ready"), wireEvent("complete")
	first := wireFrame(affectedEvent(1, "first", sdkaction.DispositionAccepted))
	watermark := wireFrame(affectedWatermark(2))
	late := wireFrame(affectedEvent(3, "late", sdkaction.DispositionUncertain))
	const diagnostic = "private-affected-diagnostic"
	withData := wireEvent("affected")
	withData.AffectedJson = first.AffectedJson
	var err error
	withData.Data, err = resourcev2.ToProtoValue(resourcev2.Value{Kind: "string", String: "unexpected"})
	if err != nil {
		t.Fatal(err)
	}
	withActivity := wireEvent("affected")
	withActivity.AffectedJson = first.AffectedJson
	withActivity.ActivityJson = []byte(`{"title":"Working"}`)
	withError := wireEvent("affected")
	withError.AffectedJson, withError.ErrorCode, withError.ErrorMessage = first.AffectedJson, "UNAVAILABLE", diagnostic
	withMessage := wireEvent("affected")
	withMessage.AffectedJson, withMessage.ErrorMessage = first.AffectedJson, diagnostic
	withFrame := wireEvent("complete")
	withFrame.AffectedJson = first.AffectedJson
	payload := func(raw string) *resourcepb.ActionStreamEvent {
		p := wireEvent("affected")
		p.AffectedJson = []byte(raw)
		return p
	}
	for _, tc := range []struct {
		name           string
		prefix         []*resourcepb.ActionStreamEvent
		bad            *resourcepb.ActionStreamEvent
		ignoreAfterEnd bool
	}{
		{"before ready", nil, first, false},
		{"missing frame", []*resourcepb.ActionStreamEvent{ready}, wireEvent("affected"), false},
		{"mixed with data", []*resourcepb.ActionStreamEvent{ready}, withData, false},
		{"mixed with presentation", []*resourcepb.ActionStreamEvent{ready}, withActivity, false},
		{"mixed with error", []*resourcepb.ActionStreamEvent{ready}, withError, false},
		{"mixed with error message", []*resourcepb.ActionStreamEvent{ready}, withMessage, false},
		{"attached to terminal", []*resourcepb.ActionStreamEvent{ready}, withFrame, false},
		{"null frame", []*resourcepb.ActionStreamEvent{ready}, payload(`null`), false},
		{"null resources", []*resourcepb.ActionStreamEvent{ready}, payload(`{"sequence":1,"resources":null,"final":true}`), false},
		{"duplicate sequence key", []*resourcepb.ActionStreamEvent{ready}, payload(`{"sequence":1,"sequence":1,"resources":[],"final":true}`), false},
		{"untrusted authority", []*resourcepb.ActionStreamEvent{ready}, payload(`{"sequence":1,"resources":[],"final":true,"authority":"` + diagnostic + `"}`), false},
		{"invalid UTF-8", []*resourcepb.ActionStreamEvent{ready}, payload(strings.Replace(string(first.AffectedJson), "uid-first", "bad\xff", 1)), false},
		{"first sequence not one", []*resourcepb.ActionStreamEvent{ready}, watermark, false},
		{"sequence gap", []*resourcepb.ActionStreamEvent{ready, first}, late, false},
		{"repeated sequence", []*resourcepb.ActionStreamEvent{ready, first}, first, false},
		{"frame after watermark", []*resourcepb.ActionStreamEvent{ready, first, watermark}, late, false},
		{"watermark after watermark", []*resourcepb.ActionStreamEvent{ready, first, watermark}, wireFrame(affectedWatermark(3)), false},
		{"after terminal", []*resourcepb.ActionStreamEvent{ready, complete}, first, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := grpc.NewServer()
			resourcepb.RegisterResourceProviderServer(s, &actionCatalogServer{})
			resourcepb.RegisterResourceAncillaryServer(s, &wireActionServer{
				descriptor: scriptedStreaming(), events: append(slices.Clone(tc.prefix), tc.bad, complete),
			})
			events, err := runStream(t, NewClient(pipe(t, s)), scriptedRequest("stream", ""))
			if tc.ignoreAfterEnd {
				if err != nil {
					t.Fatalf("trailing evidence changed the terminal result: %v", err)
				}
			} else if resourcev2.ErrorCode(err) != "INVALID_REQUEST" || !actionoutcome.IsUnknown(err) {
				t.Fatalf("bad evidence ended the stream with %v, want INVALID_REQUEST and unknown outcome", err)
			}
			if err != nil && strings.Contains(err.Error(), diagnostic) {
				t.Fatal("raw affected evidence appeared in the stream error")
			}
			if got, want := eventTypes(events), wireTypes(tc.prefix); !slices.EqualFunc(got, want, func(kind sdkaction.EventType, typ string) bool {
				return string(kind) == typ
			}) {
				t.Fatalf("forwarded %v, want %v", got, want)
			}
		})
	}
}

// What the host's client admits of events a plugin sends: the removed output event and
// malformed events are refused, a sentence that cannot cross is dropped with its
// classification kept, an event without a sentence reads with the generic one,
// and the client leaves at the terminal event.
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
		want    []sdkaction.EventType // what the client forwarded
		code    string                // how the call ended: empty is nil
		message string                // the sentence of the last forwarded error event
	}{
		{
			"previous wire version", []*resourcepb.ActionStreamEvent{{Version: 4, Type: "ready"}},
			nil, "UNSUPPORTED", "",
		},
		{
			"the removed output event", []*resourcepb.ActionStreamEvent{wireEvent("ready"), withData("output")},
			[]sdkaction.EventType{sdkaction.EventReady}, "INVALID_REQUEST", "",
		},
		{
			"an error event with its sentence",
			[]*resourcepb.ActionStreamEvent{wireEvent("ready"), failed("UNAVAILABLE", "The cluster is unreachable.")},
			[]sdkaction.EventType{sdkaction.EventReady, sdkaction.EventError}, "",
			"The cluster is unreachable.",
		},
		{
			"an error event without one",
			[]*resourcepb.ActionStreamEvent{wireEvent("ready"), failed("UNAVAILABLE", "")},
			[]sdkaction.EventType{sdkaction.EventReady, sdkaction.EventError}, "",
			genericActionFailure,
		},
		{
			"an unknown event with a classification and no sentence",
			[]*resourcepb.ActionStreamEvent{wireEvent("ready"), unknownWith("UNAVAILABLE")},
			[]sdkaction.EventType{sdkaction.EventReady, sdkaction.EventUnknown}, "",
			unknownActionOutcome,
		},
		{
			"an error event whose sentence is over the bound",
			[]*resourcepb.ActionStreamEvent{
				wireEvent("ready"), failed("UNAVAILABLE", strings.Repeat("x", MaxErrorMessageBytes+1)),
			},
			[]sdkaction.EventType{sdkaction.EventReady, sdkaction.EventError}, "",
			genericActionFailure,
		},
		{
			"a sentence without a classification",
			[]*resourcepb.ActionStreamEvent{wireEvent("ready"), failed("", "The cluster is unreachable.")},
			[]sdkaction.EventType{sdkaction.EventReady}, "INVALID_REQUEST", "",
		},
		{
			"an error event that carries no error", []*resourcepb.ActionStreamEvent{wireEvent("ready"), wireEvent("error")},
			[]sdkaction.EventType{sdkaction.EventReady}, "INVALID_REQUEST", "",
		},
		{
			"progress without data or a presentation",
			[]*resourcepb.ActionStreamEvent{wireEvent("ready"), wireEvent("progress")},
			[]sdkaction.EventType{sdkaction.EventReady}, "INVALID_REQUEST", "",
		},
		{
			"an event of no known type", []*resourcepb.ActionStreamEvent{wireEvent("ready"), wireEvent("bogus")},
			[]sdkaction.EventType{sdkaction.EventReady}, "INVALID_REQUEST", "",
		},
		{
			"cancelled with data", []*resourcepb.ActionStreamEvent{wireEvent("ready"), withData("cancelled")},
			[]sdkaction.EventType{sdkaction.EventReady}, "INVALID_REQUEST", "",
		},
		{
			"the stream is left at the terminal event",
			[]*resourcepb.ActionStreamEvent{wireEvent("ready"), withData("complete"), wireEvent("bogus")},
			[]sdkaction.EventType{sdkaction.EventReady, sdkaction.EventComplete}, "", "",
		},
		{
			"a stream of a plugin that sends no terminal event",
			[]*resourcepb.ActionStreamEvent{wireEvent("ready"), withData("progress")},
			[]sdkaction.EventType{sdkaction.EventReady, sdkaction.EventProgress}, "", "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := grpc.NewServer()
			resourcepb.RegisterResourceProviderServer(s, &actionCatalogServer{})
			resourcepb.RegisterResourceAncillaryServer(s, &wireActionServer{
				descriptor: sdkaction.Descriptor{
					ID: "test", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectRead, Streaming: true,
				},
				events: tc.sent,
			})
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
