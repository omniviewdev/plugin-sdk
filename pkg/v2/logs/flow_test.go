package logsv2

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestFlowAdmitsWhatFitsAndHoldsWhatDoesNot(t *testing.T) {
	f := newFlow(100)
	ctx := context.Background()
	if err := f.acquire(ctx, 60); err != nil {
		t.Fatal(err)
	}
	if err := f.acquire(ctx, 40); err != nil {
		t.Fatal(err)
	}
	got := make(chan error, 1)
	go func() { got <- f.acquire(ctx, 1) }()
	select {
	case <-got:
		t.Fatal("a request that does not fit was admitted")
	case <-time.After(20 * time.Millisecond):
	}
	f.release(60)
	if err := <-got; err != nil {
		t.Fatal(err)
	}
}

func TestFlowAdmitsARequestLargerThanTheBudgetWhenNothingElseIsHeld(t *testing.T) {
	f := newFlow(10)
	if err := f.acquire(context.Background(), 50); err != nil {
		t.Fatal(err)
	}
}

func TestFlowGivesUpWhenTheContextEnds(t *testing.T) {
	f := newFlow(10)
	if err := f.acquire(context.Background(), 10); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	boom := errors.New("ended")
	got := make(chan error, 1)
	go func() { got <- f.acquire(ctx, 1) }()
	cancel(boom)
	if err := <-got; !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
}

// A consumer that does not read stops the readers, not the scheduler: the calls to the session
// go on, and nothing is lost once the consumer reads again.
func TestACallDoesNotWaitOnOutputThatNobodyReads(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2, notDefault)}, withoutRecorder())
	s := r.start()
	r.waitOpens("a", 1)
	stream := r.waitStreams("a", 1)

	const lines, size = 90, 128 << 10 // 11 MiB: more than the session and its output hold
	body := strings.Repeat("x", size)
	for i := range lines {
		stream.Feed(body + string(rune('A'+i%26)))
	}
	r.pollUntil("the reader to stop for the flow budget", func() bool {
		f := r.sched().flow
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.used >= flowBudget-2*size
	})
	// Calls are served while the output is stuck.
	served := make(chan error, 1)
	go func() {
		res, err := r.m.UpdateSelection(r.pctx(), s.ID, defaultPlus("b"), 0)
		if err == nil && res.Revision <= s.Summary.Revision {
			err = errors.New("the revision did not move")
		}
		if err == nil {
			_, err = r.m.ListSources(r.pctx(), s.ID, ListSourcesRequest{})
		}
		if err == nil {
			_, err = r.m.GetSession(r.pctx(), s.ID)
		}
		served <- err
	}()
	select {
	case err := <-served:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(mustHappen):
		t.Fatal("calls waited on the output")
	}

	// The consumer reads again: every line arrives, in order.
	r.startRecorder()
	r.flushUntil("a", lines)
	got := r.rec.texts("a")
	for i := range lines {
		if want := body + string(rune('A'+i%26)); got[i] != want {
			t.Fatalf("line %d is not the line that was sent", i)
		}
	}
}

// A system line is the scheduler's own: the readers acquired no credit for it, so sending it
// must not give any back, or every marker widens the bound for the life of the session.
func TestSystemLinesLeaveTheFlowBudgetAsTheyFoundIt(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2)})
	r.start(withLimit(1))
	r.waitState("a", StateStreaming)
	r.kind.stream("a", 0).End(nil)
	r.waitState("b", StateStreaming)
	for i := 1; i <= 5; i++ {
		r.remove("b") // a line the scheduler writes
		r.flushUntil("b", i)
		r.add(src("b", 2))
		r.waitState("b", StateStreaming)
	}
	r.advance(time.Second)
	var used int64
	if err := r.sched().call(func() {
		f := r.sched().flow
		f.mu.Lock()
		used = f.used
		f.mu.Unlock()
	}); err != nil {
		t.Fatal(err)
	}
	if used != 0 {
		t.Fatalf("the flow holds %d with nothing in flight (lines of b: %q)", used, r.rec.texts("b"))
	}
}
