package logsv2

import (
	"errors"
	"io"
	"runtime"
	"testing"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

// Rule 10.

func TestTheSessionIsReadyWhenEverySourceGivenASlotAtTheStartHasOpenedEndedFailedOrTurnedPending(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2), src("p", 3, withInstance("")), src("w", 4)})
	gate := make(chan struct{})
	r.kind.onOpen = func(ctx *types.PluginContext, req OpenRequest, _ int) (io.ReadCloser, error) {
		switch req.Ref.ID {
		case "a":
			select {
			case <-gate:
			case <-ctx.Context.Done():
				return nil, ctx.Context.Err()
			}
		case "b":
			return nil, resourcev2.NewError("FORBIDDEN", "No.")
		}
		return nil, nil
	}
	r.start(withLimit(2))
	r.waitState("b", StateFailed)
	r.waitState("w", StateStreaming) // it took the slot of b; the pending source took none
	r.sync()
	if len(r.rec.eventsOf(EventSessionReady)) != 0 || r.snapshot().Status != SessionInitializing {
		t.Fatal("the session is ready while a source given a slot at the start is still opening")
	}
	close(gate)
	r.waitEvent("ready", EventSessionReady, 1)
	if got := r.snapshot().Status; got != SessionActive {
		t.Fatalf("status %v, want active", got)
	}
}

// A source that was given a slot at the start and turns pending, because its kind says it is not
// ready, has settled as far as readiness goes: it holds no slot and has nothing left to open. The
// session is ready when the other source, which is still opening, has opened.
func TestASourceGivenASlotAtTheStartThatTurnedPendingDoesNotKeepTheSessionFromBeingReady(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2)})
	gate := make(chan struct{})
	r.kind.onOpen = func(ctx *types.PluginContext, req OpenRequest, _ int) (io.ReadCloser, error) {
		switch req.Ref.ID {
		case "a":
			return nil, ErrSourceNotReady
		case "b":
			select {
			case <-gate:
			case <-ctx.Context.Done():
				return nil, ctx.Context.Err()
			}
		}
		return nil, nil
	}
	r.start(withLimit(2))
	r.waitState("a", StatePending)
	r.sync()
	if len(r.rec.eventsOf(EventSessionReady)) != 0 || r.snapshot().Status != SessionInitializing {
		t.Fatal("the session is ready while a source given a slot at the start is still opening")
	}
	close(gate)
	r.waitEvent("ready", EventSessionReady, 1)
	if got := r.snapshot().Status; got != SessionActive {
		t.Fatalf("status %v, want active", got)
	}
}

func TestASourceThatReconnectsBeforeItEverOpenedKeepsTheSessionFromBeingReady(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.kind.onOpen = failing(errors.New("down"), "a")
	r.start()
	r.waitState("a", StateReconnecting)
	r.sync()
	if len(r.rec.eventsOf(EventSessionReady)) != 0 {
		t.Fatal("the session is ready while its only source has not opened")
	}
	r.kind.onOpen = nil
	r.advance(r.waitRetry("a"))
	r.waitEvent("ready", EventSessionReady, 1)
}

func TestASessionWithNothingToOpenIsReadyAtOnce(t *testing.T) {
	for name, sources := range map[string][]LogSource{
		"no source":     nil,
		"only pending":  {src("p", 1, withInstance(""))},
		"none selected": {src("n", 1, notDefault)},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, sources)
			r.start()
			r.waitEvent("ready", EventSessionReady, 1)
			if got := r.snapshot().Status; got != SessionActive {
				t.Fatalf("status %v", got)
			}
		})
	}
}

func TestCloseSessionEndsTheSessionWithTheCauseClosedAndStopsItsStreams(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	s := r.start()
	r.waitState("a", StateStreaming)
	stream := r.waitStreams("a", 1)
	if err := r.m.CloseSession(r.pctx(), s.ID); err != nil {
		t.Fatal(err)
	}
	ended := r.waitEvent("the end", EventSessionEnded, 1)[0]
	if ended.Cause != EndClosed || ended.Message == "" {
		t.Fatalf("end %+v", ended)
	}
	if !stream.Closed() {
		t.Fatal("a stream was left open")
	}
}

func TestAStreamCommandClosesTheSession(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	s := r.start()
	r.in <- StreamInput{SessionID: s.ID, Command: StreamCommandClose}
	if ended := r.waitEvent("the end", EventSessionEnded, 1)[0]; ended.Cause != EndClosed {
		t.Fatalf("end %+v", ended)
	}
	if _, err := r.m.GetSession(r.pctx(), s.ID); resourcev2.ErrorCode(err) != "NOT_FOUND" {
		t.Fatalf("the session is still held: %v", err)
	}
}

func TestStoppingThePluginEndsItsSessionsWithTheCausePluginStopped(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.start()
	r.waitState("a", StateStreaming)
	r.m.Close()
	if ended := r.waitEvent("the end", EventSessionEnded, 1)[0]; ended.Cause != EndPluginStopped {
		t.Fatalf("end %+v", ended)
	}
}

func TestAHostThatDropsTheStreamClosesTheSessions(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	s := r.start()
	r.waitState("a", StateStreaming)
	stream := r.waitStreams("a", 1)
	r.cancelStream()
	r.waitClosed(stream)
	if _, err := r.m.GetSession(r.pctx(), s.ID); resourcev2.ErrorCode(err) != "NOT_FOUND" {
		t.Fatalf("the session is still held: %v", err)
	}
}

func TestTheEndOfTheConnectionEndsTheSessionAfterItsStreamsHaveReturned(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	release := r.kind.holdClose("a")
	t.Cleanup(release)
	var seen *types.Connection
	r.kind.onOpen = func(ctx *types.PluginContext, _ OpenRequest, _ int) (io.ReadCloser, error) {
		seen = ctx.Connection
		return nil, nil
	}
	r.start(withConnection())
	r.waitState("a", StateStreaming)
	if seen == nil || seen.ID != "c1" || seen.Data["configured"] != true {
		t.Fatalf("the source kind got the connection %+v", seen)
	}

	r.lease.retireConnection()
	ended := r.waitEvent("the end", EventSessionEnded, 1)
	if ended[0].Cause != EndConnectionLost {
		t.Fatalf("end %+v", ended[0])
	}
	select {
	case <-r.lease.returned:
		t.Fatal("the lease on the connection was released while a stream was still returning")
	default:
	}
	release()
	select {
	case <-r.lease.returned:
	case <-time.After(mustHappen):
		t.Fatal("the lease was not released once the streams had returned")
	}
}

func TestASessionThatDoesNotFollowCompletesWhenEverySelectedSourceHasEnded(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2)})
	s := r.start(withLimit(1), withFollow(false))
	r.waitState("a", StateStreaming)
	r.kind.stream("a", 0).End(nil)
	r.waitState("b", StateStreaming)
	r.sync()
	if len(r.rec.eventsOf(EventSessionEnded)) != 0 {
		t.Fatal("the session ended while a source still had its turn to come")
	}
	r.kind.stream("b", 0).End(nil)
	ended := r.waitEvent("the end", EventSessionEnded, 1)[0]
	if ended.Cause != EndCompleted {
		t.Fatalf("end %+v", ended)
	}
	// The session stays, as it ended, until it is closed.
	got, err := r.m.GetSession(r.pctx(), s.ID)
	if err != nil || got.Status != SessionEnded || got.EndCause != EndCompleted || known(got.Summary.Total) != 2 {
		t.Fatalf("session %+v %v", got, err)
	}
	if page, err := r.m.ListSources(r.pctx(), s.ID, ListSourcesRequest{}); err != nil || len(page.Sources) != 2 {
		t.Fatalf("ListSources after the end: %v %v", page, err)
	}
	if _, err := r.m.UpdateSelection(r.pctx(), s.ID, SourceSelection{}, 0); resourcev2.ErrorCode(err) != "CONFLICT" {
		t.Fatalf("UpdateSelection after the end: %v", err)
	}
	if err := r.m.CloseSession(r.pctx(), s.ID); err != nil {
		t.Fatal(err)
	}
}

func TestASessionThatFollowsDoesNotEndWhenItsSourcesHave(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.start()
	r.waitState("a", StateStreaming)
	r.kind.stream("a", 0).End(nil)
	r.waitState("a", StateEnded)
	r.sync()
	if len(r.rec.eventsOf(EventSessionEnded)) != 0 || r.snapshot().Status == SessionEnded {
		t.Fatal("a session that follows ended because its sources did")
	}
}

func TestWaitReturnsOnceTheSessionsHaveEndedAndRefusesNewOnes(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.start(withFollow(false))
	r.waitState("a", StateStreaming)
	done := make(chan struct{})
	go func() {
		r.m.Wait()
		close(done)
	}()
	r.kind.stream("a", 0).End(nil)
	select {
	case <-done:
	case <-time.After(mustHappen):
		t.Fatal("Wait did not return after the session ended")
	}
	if _, err := r.tryStart(); resourcev2.ErrorCode(err) != "CONNECTION_ERROR" {
		t.Fatalf("a session after Wait: %v", err)
	}
}

func TestCloseSessionForgetsTheSessionEvenWhenAStreamDoesNotReturn(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	stuck := make(chan struct{})
	t.Cleanup(func() { close(stuck) })
	r.kind.onOpen = func(*types.PluginContext, OpenRequest, int) (io.ReadCloser, error) {
		<-stuck // a plugin that does not honour its context
		return nil, errors.New("late")
	}
	s := r.start()
	r.waitOpens("a", 1)
	done := make(chan error, 1)
	go func() { done <- r.m.CloseSession(r.pctx(), s.ID) }()
	// The goroutine that closes the session registers its timeout on the clock when it gets to run,
	// which may be after any number of looks here: the loop is bounded by wall-clock time, and each
	// look moves the clock past the timeout, so that the one that comes after the registration fires it.
	deadline := time.Now().Add(mustHappen)
	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.m.GetSession(r.pctx(), s.ID); resourcev2.ErrorCode(err) != "NOT_FOUND" {
				t.Fatalf("the session is still held: %v", err)
			}
			return
		default:
			r.clock.Advance(sessionCloseTimeout)
			runtime.Gosched()
		}
	}
	t.Fatal("CloseSession did not give up on a stream that does not return")
}

// The input loop of the stream serves its commands in order: a close command for a session whose
// plugin code does not return must not hold up the commands after it.
func TestAStreamCommandThatClosesASessionDoesNotHoldUpTheCommandsAfterIt(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	stuck := make(chan struct{})
	t.Cleanup(func() { close(stuck) })
	r.kind.onOpen = func(_ *types.PluginContext, req OpenRequest, _ int) (io.ReadCloser, error) {
		if req.Origin.ResourceID == "stuck" {
			<-stuck // a plugin that does not honour its context
			return nil, errors.New("late")
		}
		return nil, nil
	}
	stuckSession := r.start(withFollow(false), withOrigin("stuck"))
	okSession := r.start(withFollow(false), withOrigin("ok"))
	r.waitOpens("a", 2)
	for _, id := range []string{stuckSession.ID, okSession.ID} {
		select {
		case r.in <- StreamInput{SessionID: id, Command: StreamCommandClose}:
		case <-time.After(mustHappen):
			t.Fatal("the input loop of the stream is held up by an earlier command")
		}
	}
	r.pollUntil("the second session to be closed", func() bool {
		_, err := r.m.GetSession(r.pctx(), okSession.ID)
		return err != nil
	})
}
