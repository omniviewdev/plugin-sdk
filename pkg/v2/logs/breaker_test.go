package logsv2

import (
	"io"
	"strings"
	"testing"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

// Rule 7, the half-open breaker: a run of permanent failures of one class holds the waiting
// sources back, but not for ever. After a backoff that doubles while the failures repeat, one
// waiting source is let through; if it opens, the breaker is closed.

var errForbidden = resourcev2.NewError("FORBIDDEN", "No.")

// failsWith makes the openings of the named sources fail, and lets the others open.
func failsWith(fails map[string]error) func(*types.PluginContext, OpenRequest, int) (io.ReadCloser, error) {
	return func(_ *types.PluginContext, req OpenRequest, _ int) (io.ReadCloser, error) {
		if err, ok := fails[req.Ref.ID]; ok {
			return nil, err
		}
		return nil, nil
	}
}

// behindAnOpenBreaker starts a session of the sources a, b and c with room for all of them,
// which fail with FORBIDDEN, and then adds the sources that wait behind the open breaker with
// all three slots free.
func behindAnOpenBreaker(t *testing.T, open func(*types.PluginContext, OpenRequest, int) (io.ReadCloser, error), waiting ...string) *rig {
	t.Helper()
	r := newRig(t, []LogSource{src("a", 1), src("b", 2), src("c", 3)})
	r.kind.onOpen = open
	r.start(withLimit(3))
	for _, id := range []string{"a", "b", "c"} {
		r.waitState(id, StateFailed)
	}
	r.sync()
	for i, id := range waiting {
		r.add(src(id, int64(4+i)))
	}
	for _, id := range waiting {
		if got := r.info(id); got.State != StateWaiting || got.WaitingReason != WaitingBreaker {
			t.Fatalf("%s is %v for %v, want waiting behind the breaker", id, got.State, got.WaitingReason)
		}
	}
	return r
}

func TestAnOpenBreakerLetsOneWaitingSourceTryAfterABackoffThatDoublesWhileTheFailuresRepeat(t *testing.T) {
	r := behindAnOpenBreaker(t, failsWith(map[string]error{
		"a": errForbidden, "b": errForbidden, "c": errForbidden, "d": errForbidden, "e": errForbidden,
	}), "d", "e", "f")

	// The first one goes after a second, and it alone, though two more slots are free.
	r.advance(time.Second - time.Millisecond)
	if got := r.state("d"); got != StateWaiting {
		t.Fatalf("d is %v a millisecond before the first probe", got)
	}
	r.advance(time.Millisecond)
	if got := r.state("d"); got == StateWaiting {
		t.Fatal("no source was let through an open breaker after a second")
	}
	if r.state("e") != StateWaiting || r.state("f") != StateWaiting {
		t.Fatalf("e is %v and f is %v: one source is let through at a time", r.state("e"), r.state("f"))
	}
	r.waitState("d", StateFailed)

	// It failed with the same class: the next one goes after twice as long.
	r.advance(2*time.Second - time.Millisecond)
	if got := r.state("e"); got != StateWaiting {
		t.Fatalf("e is %v a millisecond before the second probe", got)
	}
	r.advance(time.Millisecond)
	if got := r.state("e"); got == StateWaiting {
		t.Fatal("the second probe did not go after two seconds")
	}
	r.waitState("e", StateFailed)

	// And after four seconds the third, which opens: the breaker is closed.
	r.advance(4*time.Second - time.Millisecond)
	if got := r.state("f"); got != StateWaiting {
		t.Fatalf("f is %v a millisecond before the third probe", got)
	}
	r.advance(time.Millisecond)
	r.waitState("f", StateStreaming)
}

func TestAnOpenBreakerLetsNoSecondSourceThroughWhileTheFirstIsStillOpening(t *testing.T) {
	gate := make(chan struct{})
	r := behindAnOpenBreaker(t, func(ctx *types.PluginContext, req OpenRequest, _ int) (io.ReadCloser, error) {
		switch req.Ref.ID {
		case "a", "b", "c":
			return nil, errForbidden
		case "d":
			select {
			case <-gate:
			case <-ctx.Context.Done():
				return nil, ctx.Context.Err()
			}
		}
		return nil, nil
	}, "d", "e", "f")

	r.advance(time.Second)
	if got := r.state("d"); got == StateWaiting {
		t.Fatal("no source was let through an open breaker after a second")
	}
	r.waitOpens("d", 1)
	r.advance(time.Hour) // far past any backoff
	if r.state("e") != StateWaiting || r.state("f") != StateWaiting {
		t.Fatalf("e is %v and f is %v while d, the source that was let through, is still opening", r.state("e"), r.state("f"))
	}
	close(gate) // d opens: the breaker is closed, and the others go at once
	r.waitState("d", StateStreaming)
	r.waitState("e", StateStreaming)
	r.waitState("f", StateStreaming)
}

// A source that leaves while the breaker is open can leave nothing that could close it again:
// the sources that wait are let through one at a time all the same.
func TestTheBreakerClosesAfterTheOnlySourceThatStreamedLeaves(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2), src("c", 3), src("d", 4), src("e", 5)})
	r.kind.onOpen = failing(resourcev2.NewError("NOT_FOUND", "Gone."), "b", "c", "d")
	r.start(withLimit(1))
	r.waitState("a", StateStreaming)
	r.updateSelection(DefaultSelection(), 2) // b, c and d fail in turn in the second slot
	r.waitState("d", StateFailed)
	r.sync()
	if got := r.info("e"); got.State != StateWaiting || got.WaitingReason != WaitingBreaker {
		t.Fatalf("setup: e is %+v", got)
	}
	r.remove("a")      // the pod that streamed goes away, as in a rollout
	r.add(src("f", 6)) // and a new pod of the rollout arrives
	for range 24 {
		r.advance(time.Hour)
	}
	if r.state("e") == StateWaiting && r.state("f") == StateWaiting {
		t.Fatalf("nothing was let through after a day: e is waiting for %v, summary %+v", r.info("e").WaitingReason, r.summary())
	}
	r.waitState("e", StateStreaming) // the probe opens, which closes the breaker: f goes with it
	r.waitState("f", StateStreaming)
}

// A session that does not follow has no one to wait for the probes: when the breaker holds the
// rest back and nothing holds a slot, it ends, and says how many sources it did not read.
func TestASessionThatDoesNotFollowEndsWhenTheBreakerHoldsTheRestBack(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2), src("c", 3), src("d", 4)})
	r.kind.onOpen = failing(errForbidden, "a", "b", "c", "d")
	r.start(withLimit(1), withFollow(false))
	r.waitState("c", StateFailed)
	got := r.snapshot()
	if got.Status != SessionEnded || got.EndCause != EndCompleted {
		t.Fatalf("status %v, cause %v: a session that does not follow never ended", got.Status, got.EndCause)
	}
	if !strings.Contains(got.EndMessage, "1 source was not read") || !strings.Contains(got.EndMessage, "FORBIDDEN") {
		t.Fatalf("the end says %q", got.EndMessage)
	}
	if known(got.Summary.Waiting) != 1 || known(got.Summary.Failed) != 3 {
		t.Fatalf("summary %s", describeCounts(got.Summary))
	}
	if len(r.kind.opened("d")) != 0 {
		t.Fatal("d was opened: the breaker holds it back")
	}
}

// A pin under an open breaker starts nothing, so it must not stop a stream to make room.
func TestAPinUnderAnOpenBreakerDoesNotStopAStreamForNothing(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2), src("c", 3), src("d", 4)})
	r.kind.onOpen = failing(errForbidden, "b", "c", "d")
	sel := defaultPlus("p1", "p2")
	r.start(withLimit(1), withSelection(sel))
	r.waitState("a", StateStreaming)
	r.updateSelection(sel, 2)
	r.waitState("d", StateFailed)
	r.sync()
	a := r.kind.stream("a", 0)
	r.add(src("p1", 10, notDefault))
	r.add(src("p2", 11, notDefault))
	r.sync()
	if a.Closed() || r.state("a") != StateStreaming {
		t.Fatalf("a is %v (closed %v); p1 is %v and p2 is %v; summary %+v",
			r.state("a"), a.Closed(), r.state("p1"), r.state("p2"), r.summary())
	}
}
