package plugin

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/omniviewdev/plugin-sdk/internal/actionoutcome"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// untilStopped is a streaming action that is ready and then runs until it is stopped.
func untilStopped(ctx context.Context, _ resourcev2.ActionRequest, out chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]) error {
	if err := emit(ctx, out, readyEvent()); err != nil {
		return err
	}
	<-ctx.Done()
	return ctx.Err()
}

// blockingFinite is a finite action that runs until it is stopped, and tells the test
// when it has started.
func blockingFinite(started chan<- struct{}) func(context.Context, resourcev2.ActionRequest) (resourcev2.Value, error) {
	return func(ctx context.Context, _ resourcev2.ActionRequest) (resourcev2.Value, error) {
		started <- struct{}{}
		<-ctx.Done()
		return resourcev2.Value{}, ctx.Err()
	}
}

// runFinite calls a finite action in the background; the result arrives on the channel.
func runFinite(t *testing.T, c *Client, request resourcev2.ActionRequest) <-chan error {
	t.Helper()
	ctx := acceptedCatalogContext(t.Context(), t, c, request.Route)
	result := make(chan error, 1)
	go func() {
		_, err := c.Action(ctx, request)
		result <- err
	}()
	return result
}

func carriedSentence(err error) string {
	var typed *resourcev2.ResourceOperationError
	if errors.As(err, &typed) {
		return typed.Message
	}
	return ""
}

// CancelAction ends a streaming action with a cancelled event, and says it found the
// action.
func TestCancelActionEndsAStreamingActionWithACancelledEvent(t *testing.T) {
	c := scriptedPair(t, &scriptedActions{
		descriptors: []sdkaction.Descriptor{scriptedStreaming()},
		stream:      untilStopped,
	})
	l := startStream(t, c, scriptedRequest("stream", "op-1"))
	if ready := l.next(t); ready.Type != sdkaction.EventReady {
		t.Fatalf("first event %s", ready.Type)
	}
	found, err := c.CancelAction(t.Context(), "op-1")
	if err != nil || !found {
		t.Fatalf("CancelAction found=%v, err=%v", found, err)
	}
	rest, err := l.finish(t)
	if err != nil {
		t.Fatal(err)
	}
	if want := []sdkaction.EventType{sdkaction.EventCancelled}; !slices.Equal(eventTypes(rest), want) {
		t.Fatalf("events %v, want %v", eventTypes(rest), want)
	}
	if rest[0].Data != nil || rest[0].Error != nil {
		t.Fatalf("a cancelled event carries nothing: %#v", rest[0])
	}
}

// A producer can tell a stop that was asked for, by CancelAction alone, from every other end of its context.
func TestActionStopRequestedIsOnlyTheStopThatWasAskedFor(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(*testing.T, *Client, *liveStream)
		want bool
	}{
		{"CancelAction", func(t *testing.T, c *Client, _ *liveStream) {
			if found, err := c.CancelAction(t.Context(), "op-1"); err != nil || !found {
				t.Fatalf("CancelAction found=%v, err=%v", found, err)
			}
		}, true},
		{"the host leaves", func(_ *testing.T, _ *Client, l *liveStream) { l.cancel() }, false},
		{"the deadline", func(*testing.T, *Client, *liveStream) { time.Sleep(time.Minute) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				descriptor := scriptedStreaming()
				descriptor.DeadlineSeconds = 30
				running, stopped := make(chan bool, 1), make(chan bool, 1)
				c := scriptedPair(t, &scriptedActions{
					descriptors: []sdkaction.Descriptor{descriptor},
					stream: func(
						ctx context.Context, _ resourcev2.ActionRequest,
						out chan<- sdkaction.Event[
							resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation,
						],
					) error {
						running <- resourcev2.ActionStopRequested(ctx)
						if err := emit(ctx, out, readyEvent()); err != nil {
							return err
						}
						work, done := context.WithCancel(ctx) // What a producer does with its context keeps the answer.
						defer done()
						<-work.Done()
						stopped <- resourcev2.ActionStopRequested(work)
						return ctx.Err()
					},
				})
				l := startStream(t, c, scriptedRequest("stream", "op-1"))
				l.guard = time.Hour
				l.next(t)
				tc.end(t, c, l)
				if <-running {
					t.Fatal("a running action says that it was stopped")
				}
				if got := <-stopped; got != tc.want {
					t.Fatalf("stop requested = %v, want %v", got, tc.want)
				}
			})
		})
	}
}

// CancelAction ends a finite action with CANCELLED and the SDK's sentence, whatever
// the provider returned for having been stopped.
func TestCancelActionEndsAFiniteActionWithCancelled(t *testing.T) {
	for _, tc := range []struct {
		name     string
		returned func(context.Context) error
	}{
		{"it returns its context's error", func(ctx context.Context) error { return ctx.Err() }},
		{"it returns an error of its own", func(context.Context) error {
			return resourcev2.NewError("CONFLICT", "the provider's own sentence")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := make(chan struct{}, 1)
			c := scriptedPair(t, &scriptedActions{
				descriptors: []sdkaction.Descriptor{scriptedFinite()},
				finite: func(ctx context.Context, _ resourcev2.ActionRequest) (resourcev2.Value, error) {
					started <- struct{}{}
					<-ctx.Done()
					return resourcev2.Value{}, tc.returned(ctx)
				},
			})
			result := runFinite(t, c, scriptedRequest("finite", "op-finite"))
			awaitEvent(t, started, "the action starting")
			found, err := c.CancelAction(t.Context(), "op-finite")
			if err != nil || !found {
				t.Fatalf("CancelAction found=%v, err=%v", found, err)
			}
			err = awaitEvent(t, result, "the action's result")
			if got := resourcev2.ErrorCode(err); got != "CANCELLED" {
				t.Fatalf("the action answered %v, want CANCELLED", err)
			}
			if got := carriedSentence(err); got != "The action was cancelled." {
				t.Fatalf("the sentence was %q", got)
			}
		})
	}
}

// Cancellation and deadlines do not establish an outcome when the provider's
// post-dispatch fence could not validate it.
func TestActionStopPreservesMarkedResetOnBothLanes(t *testing.T) {
	for _, tc := range []struct {
		name       string
		cancelHost bool
	}{{"host cancel", true}, {"deadline", false}} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				reset := actionoutcome.MarkUnknown(resourcev2.NewError("RESET_REQUIRED", "The accepted catalog revision changed."))
				streaming, finite := scriptedStreaming(), scriptedFinite()
				streaming.DeadlineSeconds, finite.DeadlineSeconds = 30, 30
				started := make(chan struct{}, 1)
				c := scriptedPair(t, &scriptedActions{
					descriptors: []sdkaction.Descriptor{streaming, finite},
					stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- preparedTestEvent) error {
						if err := emit(ctx, out, readyEvent()); err != nil {
							return err
						}
						<-ctx.Done()
						return reset
					},
					finite: func(ctx context.Context, _ resourcev2.ActionRequest) (resourcev2.Value, error) {
						started <- struct{}{}
						<-ctx.Done()
						return resourcev2.Value{}, reset
					},
				})
				cancel := func(id string) {
					t.Helper()
					if found, err := c.CancelAction(t.Context(), id); err != nil || !found {
						t.Fatalf("CancelAction(%q) found=%v, err=%v", id, found, err)
					}
				}

				l := startStream(t, c, scriptedRequest("stream", "stream-reset"))
				l.guard = time.Hour
				if event := l.next(t); event.Type != sdkaction.EventReady {
					t.Fatalf("first stream event = %s, want ready", event.Type)
				}
				if tc.cancelHost {
					cancel("stream-reset")
				}
				events, err := l.finish(t)
				if err != nil || len(events) != 1 || events[0].Type != sdkaction.EventUnknown || resourcev2.ErrorCode(events[0].Error) != "RESET_REQUIRED" {
					t.Fatalf("stream after stop = %v, %v; want unknown RESET_REQUIRED", events, err)
				}

				request := scriptedRequest("finite", "finite-reset")
				if tc.cancelHost {
					done := runFinite(t, c, request)
					awaitEvent(t, started, "the finite action starting")
					cancel("finite-reset")
					err = awaitEvent(t, done, "the finite action's result")
				} else {
					ctx := acceptedCatalogContext(t.Context(), t, c, request.Route)
					_, err = c.Action(ctx, request)
				}
				if resourcev2.ErrorCode(err) != "RESET_REQUIRED" || !actionoutcome.IsUnknown(err) {
					t.Fatalf("finite action after stop = %v; want marked RESET_REQUIRED", err)
				}
			})
		})
	}
}

// A finite action that finished its work is not turned into a cancellation by a cancel
// that came as it finished: a result is the provider's, and so is an error that is not
// the consequence of the cancel's context.
func TestCancelActionLeavesAFiniteResultAlone(t *testing.T) {
	started, proceed := make(chan struct{}, 1), make(chan struct{})
	c := scriptedPair(t, &scriptedActions{
		descriptors: []sdkaction.Descriptor{scriptedFinite()},
		finite: func(context.Context, resourcev2.ActionRequest) (resourcev2.Value, error) {
			started <- struct{}{}
			<-proceed // The provider does not look at its context: it finishes.
			return resourcev2.Value{Kind: "string", String: "finished"}, nil
		},
	})
	ctx := acceptedCatalogContext(t.Context(), t, c, actionInput().Route)
	type outcome struct {
		value resourcev2.Value
		err   error
	}
	result := make(chan outcome, 1)
	go func() {
		value, err := c.Action(ctx, scriptedRequest("finite", "op-late"))
		result <- outcome{value, err}
	}()
	awaitEvent(t, started, "the action starting")
	if found, err := c.CancelAction(t.Context(), "op-late"); err != nil || !found {
		t.Fatalf("CancelAction found=%v, err=%v", found, err)
	}
	close(proceed)
	got := awaitEvent(t, result, "the action's result")
	if got.err != nil || got.value.String != "finished" {
		t.Fatalf("the finished action answered %#v, %v", got.value, got.err)
	}
}

// An ID that is not running is not found, and is not an error: the action has not
// registered yet, or it has returned. An ID is free again once its action returned.
func TestCancelActionOfAnIDThatIsNotRunningFindsNothing(t *testing.T) {
	c := scriptedPair(t, &scriptedActions{
		descriptors: []sdkaction.Descriptor{scriptedStreaming(), scriptedFinite()},
		stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]) error {
			return emit(ctx, out, readyEvent())
		},
		finite: func(context.Context, resourcev2.ActionRequest) (resourcev2.Value, error) {
			return resourcev2.Value{Kind: "string", String: "done"}, nil
		},
	})
	if found, err := c.CancelAction(t.Context(), "never-started"); err != nil || found {
		t.Fatalf("an unknown ID: found=%v, err=%v", found, err)
	}
	for _, action := range []string{"stream", "finite"} {
		id := "reused-" + action
		for run := range 2 { // The second run finds the ID free.
			if action == "stream" {
				events, err := runStream(t, c, scriptedRequest(action, id))
				if err != nil || events[len(events)-1].Type != sdkaction.EventComplete {
					t.Fatalf("%s run %d: %v, %v", action, run, eventTypes(events), err)
				}
			} else {
				ctx := acceptedCatalogContext(t.Context(), t, c, actionInput().Route)
				if _, err := c.Action(ctx, scriptedRequest(action, id)); err != nil {
					t.Fatalf("%s run %d: %v", action, run, err)
				}
			}
			if found, err := c.CancelAction(t.Context(), id); err != nil || found {
				t.Fatalf("%s run %d returned, yet CancelAction found=%v, err=%v", action, run, found, err)
			}
		}
	}
}

// An ID is one running action: a second registration of a live ID, on either lane, is
// INVALID_REQUEST, and leaves the first action running and cancellable by that ID.
func TestAnOperationIDThatIsRunningCannotBeRegisteredAgain(t *testing.T) {
	for _, tc := range []struct{ name, first, second string }{
		{"a stream, then a stream", "stream", "stream"},
		{"a stream, then a finite action", "stream", "finite"},
		{"a finite action, then a stream", "finite", "stream"},
		{"a finite action, then a finite action", "finite", "finite"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := make(chan struct{}, 2)
			c := scriptedPair(t, &scriptedActions{
				descriptors: []sdkaction.Descriptor{scriptedStreaming(), scriptedFinite()},
				stream:      untilStopped,
				finite:      blockingFinite(started),
			})
			const id = "dup"
			var firstStream *liveStream
			var firstFinite <-chan error
			if tc.first == "stream" {
				firstStream = startStream(t, c, scriptedRequest("stream", id))
				firstStream.next(t) // ready
			} else {
				firstFinite = runFinite(t, c, scriptedRequest("finite", id))
				awaitEvent(t, started, "the first action starting")
			}

			var refused error
			if tc.second == "stream" {
				_, refused = runStream(t, c, scriptedRequest("stream", id))
			} else {
				ctx := acceptedCatalogContext(t.Context(), t, c, actionInput().Route)
				_, refused = c.Action(ctx, scriptedRequest("finite", id))
			}
			if resourcev2.ErrorCode(refused) != "INVALID_REQUEST" {
				t.Fatalf("the second registration answered %v, want INVALID_REQUEST", refused)
			}
			if len(started) != 0 {
				t.Fatal("the refused action ran")
			}

			// The first action runs on, and the ID still cancels it.
			if found, err := c.CancelAction(t.Context(), id); err != nil || !found {
				t.Fatalf("CancelAction found=%v, err=%v", found, err)
			}
			if tc.first == "stream" {
				rest, err := firstStream.finish(t)
				if err != nil || !slices.Equal(eventTypes(rest), []sdkaction.EventType{sdkaction.EventCancelled}) {
					t.Fatalf("the first stream: %v, %v", eventTypes(rest), err)
				}
			} else if got := resourcev2.ErrorCode(awaitEvent(t, firstFinite, "the first action's result")); got != "CANCELLED" {
				t.Fatalf("the first action answered %s, want CANCELLED", got)
			}
		})
	}
}

// holdingStream holds the first progress event of a stream back, as a host that is slow
// to read does, until the test lets it go.
type holdingStream struct {
	grpc.ServerStream

	once    *sync.Once
	held    chan struct{}
	release chan struct{}
}

func (s *holdingStream) SendMsg(m any) error {
	if event, ok := m.(*resourcepb.ActionStreamEvent); ok && event.Type == string(sdkaction.EventProgress) {
		s.once.Do(func() { close(s.held) })
		<-s.release
	}
	return s.ServerStream.SendMsg(m)
}

// The SDK reads why the producer's context ended once, when the producer returns, and
// releases the operation's ID then: a CancelAction that comes later finds nothing and
// cannot turn the producer's error into a cancellation, however long the host takes to
// read what the producer sent.
func TestCancelActionAfterTheProducerReturnedLeavesItsOutcome(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		held, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		failure := resourcev2.NewError("UNAVAILABLE", "The cluster is unreachable.")
		c := scriptedPair(t, &scriptedActions{
			descriptors: []sdkaction.Descriptor{scriptedStreaming()},
			stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]) error {
				if err := emitAll(ctx, out, readyEvent(), progressEvent("working")); err != nil {
					return err
				}
				return failure
			},
		}, grpc.StreamInterceptor(func(
			srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler,
		) error {
			return handler(srv, &holdingStream{ServerStream: ss, once: &once, held: held, release: release})
		}))
		l := startStream(t, c, scriptedRequest("stream", "returned-first"))
		awaitEvent(t, held, "the relay holding the progress event")
		// Everything else is blocked now: the producer has returned, with its error, and
		// the relay still holds the event it was sending.
		synctest.Wait()
		if found, err := c.CancelAction(t.Context(), "returned-first"); err != nil || found {
			t.Fatalf("the producer returned, yet CancelAction found=%v, err=%v", found, err)
		}
		close(release)
		events, err := l.finish(t)
		if err != nil {
			t.Fatal(err)
		}
		want := []sdkaction.EventType{
			sdkaction.EventReady, sdkaction.EventProgress, sdkaction.EventUnknown,
		}
		if !slices.Equal(eventTypes(events), want) {
			t.Fatalf("events %v, want %v: the late cancel changed the outcome", eventTypes(events), want)
		}
		if last := events[len(events)-1]; last.Error.Code != "UNAVAILABLE" {
			t.Fatalf("the outcome was %#v", last.Error)
		}
	})
}

// The deadline of an action (deadlineSeconds, else 600 s), enforced in the plugin,
// ends it on both lanes with TIMEOUT and the SDK's sentence: a stream's last events
// still cross before the error event. The clock is the test's: no real time passes.
func TestActionDeadlineEndsBothLanesWithTimeout(t *testing.T) {
	const sentence = "The action did not finish within its deadline."
	streaming, finite := scriptedStreaming(), scriptedFinite()
	streaming.DeadlineSeconds, finite.DeadlineSeconds = 30, 30
	synctest.Test(t, func(t *testing.T) {
		c := scriptedPair(t, &scriptedActions{
			descriptors: []sdkaction.Descriptor{streaming, finite},
			stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]) error {
				if err := emitAll(ctx, out, readyEvent(), progressEvent("working")); err != nil {
					return err
				}
				<-ctx.Done()
				out <- progressEvent("giving up") // The deadline ended the action, not the stream.
				return ctx.Err()
			},
			finite: func(ctx context.Context, _ resourcev2.ActionRequest) (resourcev2.Value, error) {
				<-ctx.Done()
				return resourcev2.Value{}, ctx.Err()
			},
		})
		start := time.Now()
		l := startStream(t, c, scriptedRequest("stream", ""))
		l.guard = time.Hour
		events, err := l.finish(t)
		if err != nil {
			t.Fatal(err)
		}
		want := []sdkaction.EventType{
			sdkaction.EventReady, sdkaction.EventProgress, sdkaction.EventProgress,
			sdkaction.EventUnknown,
		}
		if !slices.Equal(eventTypes(events), want) {
			t.Fatalf("stream events %v, want %v", eventTypes(events), want)
		}
		if last := events[len(events)-1]; last.Error == nil || last.Error.Code != "TIMEOUT" || last.Error.Message != sentence {
			t.Fatalf("the stream ended with %#v, want TIMEOUT: %q", last.Error, sentence)
		}
		if events[2].Data.String != "giving up" {
			t.Fatalf("the producer's last words were lost: %#v", events[2])
		}
		if got := time.Since(start); got != 30*time.Second {
			t.Fatalf("the stream ended after %v, want its deadline: 30s", got)
		}

		start = time.Now()
		ctx := acceptedCatalogContext(t.Context(), t, c, actionInput().Route)
		_, err = c.Action(ctx, scriptedRequest("finite", ""))
		if resourcev2.ErrorCode(err) != "TIMEOUT" || carriedSentence(err) != sentence {
			t.Fatalf("the finite action answered %v, want TIMEOUT: %q", err, sentence)
		}
		if got := time.Since(start); got != 30*time.Second {
			t.Fatalf("the finite action ended after %v, want its deadline: 30s", got)
		}
	})
}

// A descriptor that declares no deadline gives its action 600 s, to the second.
func TestActionWithoutADeadlineHasSixHundredSeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := scriptedPair(t, &scriptedActions{
			descriptors: []sdkaction.Descriptor{scriptedStreaming()},
			stream:      untilStopped,
		})
		l := startStream(t, c, scriptedRequest("stream", ""))
		l.guard = time.Hour
		l.next(t) // ready
		time.Sleep(599 * time.Second)
		synctest.Wait()
		select {
		case v := <-l.events:
			t.Fatalf("an event after 599 s: %#v", v)
		case err := <-l.done:
			t.Fatalf("the stream ended after 599 s: %v", err)
		default:
		}
		time.Sleep(time.Second)
		rest, err := l.finish(t)
		if err != nil || len(rest) != 1 || rest[0].Type != sdkaction.EventUnknown || rest[0].Error.Code != "TIMEOUT" {
			t.Fatalf("after 600 s: %#v, %v", rest, err)
		}
	})
}

func TestActionDeadline(t *testing.T) {
	for _, tc := range []struct {
		name       string
		descriptor *sdkaction.Descriptor
		want       time.Duration
	}{
		{"an action that is not described", nil, 600 * time.Second},
		{"a descriptor with no deadline", &sdkaction.Descriptor{Effect: sdkaction.EffectRead}, 600 * time.Second},
		{"one second", &sdkaction.Descriptor{Effect: sdkaction.EffectRead, DeadlineSeconds: 1}, time.Second},
		{
			"the longest", &sdkaction.Descriptor{Effect: sdkaction.EffectRead, DeadlineSeconds: sdkaction.MaxDeadlineSeconds},
			sdkaction.MaxDeadlineSeconds * time.Second,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := actionDeadline(tc.descriptor); got != tc.want {
				t.Fatalf("deadline %v, want %v", got, tc.want)
			}
		})
	}
}

// An operation reads why its context ended once, when its producer returns, and a
// later cancel finds nothing.
func TestOperationEndReadsItsCauseOnce(t *testing.T) {
	var registry operationRegistry
	cancelled, err := registry.start(t.Context(), "cancelled", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !registry.cancel("cancelled") {
		t.Fatal("a running operation was not found")
	}
	if cause := cancelled.end(); !errors.Is(cause, errCancelRequested) {
		t.Fatalf("cause %v, want the cancel", cause)
	}
	if registry.cancel("cancelled") {
		t.Fatal("an operation that ended was found")
	}
	if cause := cancelled.end(); !errors.Is(cause, errCancelRequested) {
		t.Fatalf("a second end read %v", cause)
	}

	// A producer that returned with its context live keeps that outcome: nothing that
	// happens to the context afterwards is read.
	live, err := registry.start(t.Context(), "live", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cause := live.end(); cause != nil {
		t.Fatalf("a live context ended with cause %v", cause)
	}
	if cause := live.end(); cause != nil {
		t.Fatalf("a second end read %v after the context was released", cause)
	}

	// Another end of the context is another cause, and the registered ID is released
	// with it.
	parent, stop := context.WithCancelCause(t.Context())
	closed, err := registry.start(parent, "closed", nil)
	if err != nil {
		t.Fatal(err)
	}
	stop(errors.New("generation retired"))
	if cause := closed.end(); cause == nil || errors.Is(cause, errCancelRequested) || errors.Is(cause, errDeadline) {
		t.Fatalf("cause %v, want the retirement", cause)
	}
}

// The registry is used from every call at once: an ID holds one registration at a
// time, a cancel only ever reaches the registration that holds it, and nothing is left
// behind. Run it under the race detector.
func TestOperationRegistryUnderConcurrentUse(t *testing.T) {
	const ids, workersPerID, rounds = 4, 4, 200
	var registry operationRegistry
	var live [ids]atomic.Int32
	var group sync.WaitGroup
	for worker := range ids * workersPerID {
		id := worker % ids
		name := fmt.Sprintf("op-%d", id)
		group.Add(1)
		go func() {
			defer group.Done()
			for range rounds {
				ctx, cancel := context.WithCancelCause(context.Background())
				release, err := registry.register(name, cancel)
				if err != nil {
					if resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
						t.Errorf("a refused registration answered %v", err)
					}
					cancel(nil)
					registry.cancel(name) // Reaches the registration that holds the ID.
					continue
				}
				if live[id].Add(1) != 1 {
					t.Errorf("%s holds more than one registration", name)
				}
				registry.cancel(name)
				select {
				case <-ctx.Done():
				case <-time.After(scopeWatchGuard): // Bounded so that a lost registration fails the test, not the run.
					t.Errorf("%s was not cancelled by its ID", name)
					release()
					return
				}
				if cause := context.Cause(ctx); !errors.Is(cause, errCancelRequested) {
					t.Errorf("a cancelled registration read cause %v", cause)
				}
				live[id].Add(-1)
				release()
				release() // A release is idempotent: the second must not free a successor's registration.
				cancel(nil)
			}
		}()
	}
	group.Wait()
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if len(registry.running) != 0 {
		t.Fatalf("%d registrations were left behind", len(registry.running))
	}
}

// The server admits a CancelAction through the strict wire like every other frame,
// and refuses a malformed ID before it looks anything up.
func TestCancelActionAdmitsOnlyAValidRequest(t *testing.T) {
	s := grpc.NewServer()
	RegisterServer(s, &scriptedActions{})
	conn := pipe(t, s)
	c := NewClient(conn)
	for _, id := range []string{"", strings.Repeat("a", 65), "has space", "slash/x", "ünïcode", "a;b"} {
		if _, err := c.CancelAction(t.Context(), id); resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
			t.Errorf("the client sent the ID %q: %v", id, err)
		}
	}
	for _, id := range []string{"a", strings.Repeat("a", 64), "Az09._-"} {
		if found, err := c.CancelAction(t.Context(), id); err != nil || found {
			t.Errorf("the ID %q: found=%v, err=%v", id, found, err)
		}
	}

	frame := func(parts ...[]byte) []byte {
		return slices.Concat(parts...)
	}
	version := func(v byte) []byte { return []byte{8, v} }
	operation := func(id string) []byte { return bytesField(2, []byte(id)) }
	for _, tc := range []struct {
		name string
		data []byte
		code string
	}{
		{"a valid request", frame(version(byte(contract.ResourceWire)), operation("ok")), ""},
		{"previous wire version", frame(version(4), operation("ok")), "UNSUPPORTED"},
		{"no version", operation("ok"), "UNSUPPORTED"},
		{"an empty ID", frame(version(byte(contract.ResourceWire))), "INVALID_REQUEST"},
		{"an ID of the wrong alphabet", frame(version(byte(contract.ResourceWire)), operation("a b")), "INVALID_REQUEST"},
		{"an ID twice", frame(version(byte(contract.ResourceWire)), operation("a"), operation("b")), "INVALID_REQUEST"},
		{
			"a field no one declared",
			frame(version(byte(contract.ResourceWire)), operation("ok"), bytesField(protowire.Number(9), []byte("x"))),
			"UNSUPPORTED",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out resourcepb.CancelActionResponse
			err := conn.Invoke(
				t.Context(),
				resourcepb.ResourceAncillary_CancelAction_FullMethodName,
				&resourcepb.CancelActionRequest{},
				&out,
				grpc.ForceCodecV2(rawCodec{data: tc.data}),
			)
			if got := resourcev2.ErrorCode(domainError(err)); (tc.code == "") != (err == nil) || err != nil && got != tc.code {
				t.Fatalf("answered %v (class %s), want %q", err, got, tc.code)
			}
		})
	}
}

// A cancel that races the producer's return is consistent: when CancelAction found the
// action, the producer reads errCancelRequested as the cause of its context's end, and
// when the producer's return came first, CancelAction finds nothing and the cause is
// not a cancellation. A registry that cancels after it unlocks, or reads the cause
// before it releases the ID, breaks this.
func TestCancelRacingTheProducersReturnIsConsistent(t *testing.T) {
	var registry operationRegistry
	for i := range 20000 {
		op, err := registry.start(context.Background(), "race", nil)
		if err != nil {
			t.Fatal(err)
		}
		var found bool
		var wg sync.WaitGroup
		wg.Add(1)
		go func() { defer wg.Done(); found = registry.cancel("race") }()
		cause := op.end()
		wg.Wait()
		if found != errors.Is(cause, errCancelRequested) {
			t.Fatalf("iteration %d: found=%v, cause %v", i, found, cause)
		}
	}
}
