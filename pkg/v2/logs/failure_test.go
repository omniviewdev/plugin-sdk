package logsv2

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

// Rule 7.

// failing makes the openings of the named sources fail with an error of a class; the
// others open.
func failing(err error, ids ...string) func(*types.PluginContext, OpenRequest, int) (io.ReadCloser, error) {
	return func(_ *types.PluginContext, req OpenRequest, _ int) (io.ReadCloser, error) {
		for _, id := range ids {
			if req.Ref.ID == id {
				return nil, err
			}
		}
		return nil, nil
	}
}

func TestAPermanentFailureFailsTheSourceAtOnceReleasesItsSlotAndIsNotRetried(t *testing.T) {
	for _, code := range []string{
		"NOT_FOUND", "FORBIDDEN", "PERMISSION_DENIED", "UNAUTHORIZED", "INVALID_REQUEST", "INVALID_INPUT", "UNSUPPORTED",
	} {
		t.Run(code, func(t *testing.T) {
			r := newRig(t, []LogSource{src("a", 1), src("b", 2)})
			r.kind.onOpen = failing(resourcev2.NewError(code, "No log for you."), "a")
			r.start(withLimit(1))
			r.waitState("a", StateFailed)
			r.waitState("b", StateStreaming) // the slot is free at once
			info := r.info("a")
			if info.FailureCode != code || info.FailureMessage != "No log for you." {
				t.Fatalf("failure %q %q", info.FailureCode, info.FailureMessage)
			}
			r.advance(time.Hour)
			if n := len(r.kind.opened("a")); n != 1 {
				t.Fatalf("a failed source was opened %d times", n)
			}
			// A failed source never changes the status of the session.
			if got := r.snapshot(); got.Status != SessionActive || known(got.Summary.Failed) != 1 || got.Summary.FailureClass != code {
				t.Fatalf("session %v %s class %q", got.Status, describeCounts(got.Summary), got.Summary.FailureClass)
			}
			// The failure is a line in the order of the others.
			r.waitLines("a", 1)
			if marker := r.rec.texts("a"); len(marker) != 1 || !strings.Contains(marker[0], code) {
				t.Fatalf("failure lines %q", marker)
			}
		})
	}
}

func TestATransientFailureKeepsTheSlotAndOpensAgainAfterABackoff(t *testing.T) {
	for name, err := range map[string]error{
		"classified":   resourcev2.NewError("UNAVAILABLE", "Try later."),
		"unclassified": errors.New("connection reset by peer"),
		"timeout":      resourcev2.NewError("TIMEOUT", "Slow."),
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, []LogSource{src("a", 1), src("b", 2)})
			r.kind.onOpen = func(_ *types.PluginContext, req OpenRequest, attempt int) (io.ReadCloser, error) {
				if req.Ref.ID == "a" && attempt == 0 {
					return nil, err
				}
				return nil, nil
			}
			r.start(withLimit(1))
			r.waitState("a", StateReconnecting)
			delay := r.waitRetry("a")
			if delay != time.Second {
				t.Fatalf("first backoff %v, want 1s", delay)
			}
			if len(r.kind.opened("b")) != 0 {
				t.Fatal("a source that reconnects gave up its slot")
			}
			r.advance(delay - time.Millisecond)
			if len(r.kind.opened("a")) != 1 {
				t.Fatal("the source opened before its backoff")
			}
			r.advance(time.Millisecond)
			r.waitState("a", StateStreaming)
			if len(r.kind.opened("a")) != 2 || r.info("a").FailureCode != "" {
				t.Fatalf("a was opened %d times, failure %q", len(r.kind.opened("a")), r.info("a").FailureCode)
			}
		})
	}
}

func TestAStreamThatBreaksReconnectsAndDoesNotLeakTheNativeError(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.start()
	r.waitState("a", StateStreaming)
	r.kind.stream("a", 0).End(errors.New("read tcp 10.0.0.7:443: connection reset"))
	r.waitState("a", StateReconnecting)
	info := r.info("a")
	if info.FailureCode != "" || info.FailureMessage != "" {
		t.Fatalf("a source that reconnects reports a failure: %+v", info)
	}
}

func TestBackoffDoublesFromOneSecondToThirtyWithNoAttemptCap(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.kind.onOpen = failing(errors.New("down"), "a")
	r.start()
	want := []time.Duration{1, 2, 4, 8, 16, 30, 30, 30}
	for i, w := range want {
		r.waitOpens("a", i+1)
		delay := r.waitRetry("a")
		if delay != w*time.Second {
			t.Fatalf("backoff after attempt %d is %v, want %v", i+1, delay, w*time.Second)
		}
		r.advance(delay)
	}
	r.waitOpens("a", len(want)+1)
	r.waitRetry("a")
	if got := r.state("a"); got != StateReconnecting {
		t.Fatalf("a is %v after %d attempts, want reconnecting", got, len(want)+1)
	}
}

func TestBackoffIsSpreadByTheJitterWithinOneAndThirtySeconds(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)}, withJitter(func(d time.Duration) time.Duration { return d * 2 }))
	r.kind.onOpen = failing(errors.New("down"), "a")
	r.start()
	r.waitOpens("a", 1)
	if d := r.waitRetry("a"); d != 2*time.Second {
		t.Fatalf("spread first backoff %v, want 2s", d)
	}
	r2 := newRig(t, []LogSource{src("a", 1)}, withJitter(func(d time.Duration) time.Duration { return d / 10 }))
	r2.kind.onOpen = failing(errors.New("down"), "a")
	r2.start()
	r2.waitOpens("a", 1)
	if d := r2.waitRetry("a"); d != time.Second {
		t.Fatalf("a backoff below the floor is %v, want 1s", d)
	}
	r3 := newRig(t, []LogSource{src("a", 1)}, withJitter(func(d time.Duration) time.Duration { return d * 10 }))
	r3.kind.onOpen = failing(errors.New("down"), "a")
	r3.start()
	r3.waitOpens("a", 1)
	if d := r3.waitRetry("a"); d != 10*time.Second {
		t.Fatalf("spread first backoff %v, want 10s", d)
	}
	r3.advance(10 * time.Second)
	r3.waitOpens("a", 2)
	r3.waitRetry("a")
	r3.advance(30 * time.Second)
	r3.waitOpens("a", 3)
	r3.waitRetry("a")
	r3.advance(30 * time.Second)
	r3.waitOpens("a", 4)
	if d := r3.waitRetry("a"); d != 30*time.Second {
		t.Fatalf("a backoff above the ceiling is %v, want 30s", d)
	}
}

func TestAStreamThatHeldForThirtySecondsStartsItsBackoffOverAfterItBreaks(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.kind.onOpen = func(_ *types.PluginContext, _ OpenRequest, attempt int) (io.ReadCloser, error) {
		if attempt < 2 {
			return nil, errors.New("down")
		}
		return nil, nil
	}
	r.start()
	r.waitOpens("a", 1)
	r.advance(r.waitRetry("a")) // 1 s
	r.waitOpens("a", 2)
	if d := r.waitRetry("a"); d != 2*time.Second {
		t.Fatalf("second backoff %v, want 2s", d)
	}
	r.advance(2 * time.Second)
	r.waitState("a", StateStreaming)
	r.advance(StableAfter)
	r.kind.stream("a", 0).End(errors.New("broke"))
	if d := r.waitRetry("a"); d != time.Second {
		t.Fatalf("backoff after a stream that held %v, want 1s", d)
	}
}

func TestADeselectedSourceThatReconnectsReleasesItsSlotAndIsNotOpenedAgain(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2)})
	r.kind.onOpen = failing(errors.New("down"), "a")
	r.start(withLimit(1))
	r.waitState("a", StateReconnecting)
	r.waitRetry("a")
	r.updateSelection(SourceSelection{Rules: []SourceRule{{Text: "b"}}}, 0)
	r.waitState("b", StateStreaming) // a's slot was free at once
	if r.state("a") != StateAvailable {
		t.Fatalf("a is %v", r.state("a"))
	}
	r.advance(time.Hour)
	if n := len(r.kind.opened("a")); n != 1 {
		t.Fatalf("a deselected source was opened %d times", n)
	}
}

// The breaker.

func TestThreePermanentFailuresOfOneClassInARowHoldBackTheWaitingSources(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2), src("c", 3), src("d", 4)})
	r.kind.onOpen = failing(resourcev2.NewError("FORBIDDEN", "No."), "a", "b", "c", "d")
	r.start(withLimit(1))
	r.waitState("c", StateFailed)
	r.sync()
	if len(r.kind.opened("d")) != 0 {
		t.Fatal("a source was promoted after three failures of one class")
	}
	info := r.info("d")
	if info.State != StateWaiting || info.WaitingReason != WaitingBreaker {
		t.Fatalf("d is %v for %v, want waiting for the breaker", info.State, info.WaitingReason)
	}
	if got := r.summary(); got.FailureClass != "FORBIDDEN" || known(got.Failed) != 3 || known(got.Waiting) != 1 {
		t.Fatalf("summary %s class %q", describeCounts(got), got.FailureClass)
	}
}

func TestFailuresOfDifferentClassesDoNotTripTheBreaker(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2), src("c", 3), src("d", 4)})
	r.kind.onOpen = func(_ *types.PluginContext, req OpenRequest, _ int) (io.ReadCloser, error) {
		switch req.Ref.ID {
		case "a", "c":
			return nil, resourcev2.NewError("FORBIDDEN", "No.")
		case "b":
			return nil, resourcev2.NewError("NOT_FOUND", "Gone.")
		}
		return nil, nil
	}
	r.start(withLimit(1))
	r.waitState("d", StateStreaming)
}

func TestASourceThatOpensEndsTheRunOfFailures(t *testing.T) {
	r := newRig(t, []LogSource{
		src("a", 1), src("b", 2), src("c", 3), src("d", 4), src("e", 5), src("f", 6), src("g", 7),
	})
	r.kind.onOpen = func(_ *types.PluginContext, req OpenRequest, _ int) (io.ReadCloser, error) {
		if req.Ref.ID == "c" {
			return nil, nil
		}
		return nil, resourcev2.NewError("FORBIDDEN", "No.")
	}
	r.start(withLimit(1))
	r.waitState("c", StateStreaming) // a and b failed first
	r.kind.stream("c", 0).End(nil)
	r.waitState("f", StateFailed) // d, e and f fail in a run of their own
	r.sync()
	if len(r.kind.opened("e")) == 0 {
		t.Fatal("the run of failures was not ended by the source that opened")
	}
	if len(r.kind.opened("g")) != 0 {
		t.Fatal("g was promoted after the second run of three failures")
	}
}

func TestWaitingSourcesAreHeldBackWhileEverySourceThatIsOpenReconnects(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2)})
	r.start(withLimit(3))
	r.waitState("a", StateStreaming)
	r.waitState("b", StateStreaming)
	r.kind.stream("a", 0).End(errors.New("down"))
	r.kind.stream("b", 0).End(errors.New("down"))
	r.waitState("a", StateReconnecting)
	r.waitState("b", StateReconnecting)
	r.add(src("c", 3)) // a slot is free, and the sources that hold the others cannot reach their source
	info := r.info("c")
	if info.State != StateWaiting || info.WaitingReason != WaitingBreaker || len(r.kind.opened("c")) != 0 {
		t.Fatalf("c is %v for %v after %d openings", info.State, info.WaitingReason, len(r.kind.opened("c")))
	}
	if got := r.summary().FailureClass; got == "" {
		t.Fatal("the summary carries no class for the sources that reconnect")
	}
	r.advance(r.waitRetry("a"))
	r.waitState("a", StateStreaming) // one source is back: the breaker is open no more
	r.waitState("c", StateStreaming)
}

func TestAChangeOfTheSelectionGivesTheBreakerAFreshStart(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2), src("c", 3), src("d", 4)})
	r.kind.onOpen = failing(resourcev2.NewError("FORBIDDEN", "No."), "a", "b", "c")
	r.start(withLimit(1))
	r.waitState("c", StateFailed)
	r.sync()
	if len(r.kind.opened("d")) != 0 {
		t.Fatal("d was promoted")
	}
	r.updateSelection(SourceSelection{Rules: []SourceRule{{DefaultsOnly: true}}, Exclude: []SourceRef{{ID: "a"}}}, 0)
	r.waitState("d", StateStreaming)
}

func TestAPinOnAFailedSourceAsksForAnotherTry(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.kind.onOpen = func(_ *types.PluginContext, _ OpenRequest, attempt int) (io.ReadCloser, error) {
		if attempt == 0 {
			return nil, resourcev2.NewError("FORBIDDEN", "No.")
		}
		return nil, nil
	}
	r.start()
	r.waitState("a", StateFailed)
	r.updateSelection(defaultPlus("a"), 0)
	r.waitState("a", StateStreaming)
	if info := r.info("a"); info.FailureCode != "" || len(r.kind.opened("a")) != 2 {
		t.Fatalf("a: failure %q, %d openings", info.FailureCode, len(r.kind.opened("a")))
	}
}

// A session that follows retries a source that fails with a transient error for as long as it is
// selected. One that does not follow has no one to wait for it: it gives the source five attempts
// and then fails it, so that the session can complete.
func TestASessionThatDoesNotFollowGivesATransientlyFailingSourceFiveAttemptsAndThenFailsIt(t *testing.T) {
	const attempts = 5
	r := newRig(t, []LogSource{src("a", 1), src("b", 2)})
	r.kind.onOpen = failing(errors.New("down"), "a")
	r.start(withFollow(false))
	for i := 1; i < attempts; i++ {
		r.waitOpens("a", i)
		r.advance(r.waitRetry("a"))
	}
	r.waitOpens("a", attempts)
	r.sig.await(t, "the last attempt to fail a", func() bool {
		info, _ := r.rec.stateOf("a")
		return info.State == StateFailed || info.State == StateReconnecting && len(r.kind.opened("a")) >= attempts
	})
	if got := r.state("a"); got != StateFailed {
		t.Fatalf("a is %v after %d attempts, want failed", got, len(r.kind.opened("a")))
	}
	r.advance(time.Hour)
	if n := len(r.kind.opened("a")); n != attempts {
		t.Fatalf("a was opened %d times", n)
	}
	// Failing a does not count as a run of permanent failures, and b goes on: the session
	// completes when b has ended.
	if got := r.snapshot(); known(got.Summary.Failed) != 1 || got.Status == SessionEnded {
		t.Fatalf("session %v %s", got.Status, describeCounts(got.Summary))
	}
	// b opens on its own, not after a has failed: wait for its stream.
	r.waitStreams("b", 1).End(nil)
	if ended := r.waitEvent("the end", EventSessionEnded, 1)[0]; ended.Cause != EndCompleted {
		t.Fatalf("end %+v", ended)
	}
}

// sentinel changes the label of a selected source and waits for the event that says so. The
// events before it in the output have been recorded when it returns.
func (r *rig) sentinel(id string, rank int64, n int) {
	r.t.Helper()
	label := fmt.Sprint("sentinel-", n)
	s := src(id, rank)
	s.Label = label
	r.update(s)
	r.sig.await(r.t, "the sentinel event of "+id, func() bool {
		info, ok := r.rec.stateOf(id)
		return ok && info.Label == label
	})
}

// A waiting source says why it waits, and is told again when that changes: the limit, or the
// breaker while every source that holds a slot is reconnecting.
func TestAWaitingSourceIsToldWhenItsReasonChangesBetweenTheLimitAndTheBreaker(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2), src("w", 3)})
	r.start(withLimit(1))
	r.waitState("a", StateStreaming)
	a := r.waitStreams("a", 1)
	a.End(errors.New("down")) // every source that holds a slot reconnects: the breaker is open
	r.waitState("a", StateReconnecting)
	r.sentinel("w", 3, 1)
	if got, _ := r.rec.stateOf("b"); got.State != StateWaiting || got.WaitingReason != WaitingBreaker {
		t.Fatalf("b was told %v for %v while the breaker is open", got.State, got.WaitingReason)
	}
	r.advance(r.waitRetry("a"))
	r.waitState("a", StateStreaming) // a source opens: the breaker is closed, and the limit holds b
	r.sentinel("w", 3, 2)
	if got, _ := r.rec.stateOf("b"); got.State != StateWaiting || got.WaitingReason != WaitingLimit {
		t.Fatalf("b was told %v for %v once the breaker closed", got.State, got.WaitingReason)
	}
}
