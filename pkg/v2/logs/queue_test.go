package logsv2

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The scheduler queues what it has to say while the output is full. Lines hold credit of the flow
// budget; the events must not grow the queue without bound, and the end of the session must
// reach the consumer.

// queued is the number of frames the scheduler holds that the output has not taken.
func (r *rig) queued() int {
	r.t.Helper()
	var n int
	s := r.sched()
	if err := s.call(func() { n = len(s.outq) - s.outHead }); err != nil {
		r.t.Fatalf("queued: %v", err)
	}
	return n
}

// queuedSummaries is the number of summary events among them.
func (r *rig) queuedSummaries() int {
	r.t.Helper()
	var n int
	s := r.sched()
	if err := s.call(func() {
		for _, f := range s.outq[s.outHead:] {
			if f.out.Event != nil && f.out.Event.Type == EventSummary {
				n++
			}
		}
	}); err != nil {
		r.t.Fatalf("queuedSummaries: %v", err)
	}
	return n
}

func TestEventsAreBoundedWhileTheOutputIsStalledAndTheLastOfThemIsDeliveredWhenItDrains(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1, withInstance(""))}, withoutRecorder())
	r.start()
	const updates = 2000
	for i := range updates {
		s := src("a", 1, withInstance(""))
		s.Label = fmt.Sprint("label-", i)
		r.send(SourceEvent{Type: SourceUpdated, Source: s})
	}
	if q := r.queued(); q > 100 {
		t.Fatalf("%d frames are queued while nobody reads", q)
	}
	// The consumer comes back: what was held back is not lost.
	r.startRecorder()
	last := fmt.Sprint("label-", updates-1)
	r.sig.await(t, "the last state of a", func() bool {
		info, _ := r.rec.stateOf("a")
		return info.Label == last
	})
}

func TestASummaryThatIsStillQueuedIsReplacedByTheNextOne(t *testing.T) {
	r := newRig(t, nil, withoutRecorder())
	r.start()
	const changes = 40
	for i := range changes {
		r.add(src(fmt.Sprint("n", i), int64(i), notDefault))
		r.advance(SummaryInterval) // each change in a window of its own: a summary for each
	}
	if n := r.queuedSummaries(); n > 1 {
		t.Fatalf("%d summaries are queued while nobody reads, want the latest alone", n)
	}
	r.startRecorder()
	r.sig.await(t, "the summary of the last change", func() bool {
		all := summaries(r)
		return len(all) > 0 && known(all[len(all)-1].Total) == changes
	})
}

// The last summary the consumer gets is the last picture of the session, even when the window of
// the throttle was still open at its end.
func TestTheFinalSummaryIsSentBeforeTheEndOfTheSessionWhateverTheThrottleSays(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	s := r.start()
	r.waitState("a", StateStreaming)
	r.add(src("b", 2, notDefault))
	r.waitEvent("the first summary", EventSummary, 1)
	r.add(src("c", 3, notDefault)) // inside the window of the throttle: held back
	if err := r.m.CloseSession(r.pctx(), s.ID); err != nil {
		t.Fatal(err)
	}
	r.waitEvent("the end", EventSessionEnded, 1)

	r.rec.mu.Lock()
	defer r.rec.mu.Unlock()
	lastSummary, ended := -1, -1
	for i, f := range r.rec.frames {
		switch {
		case f.Event != nil && f.Event.Type == EventSummary:
			lastSummary = i
		case f.Event != nil && f.Event.Type == EventSessionEnded:
			ended = i
		}
	}
	if lastSummary < 0 || ended < 0 || lastSummary > ended {
		t.Fatalf("the last summary is frame %d, the end frame %d", lastSummary, ended)
	}
	if got := r.rec.frames[lastSummary].Event.Summary; known(got.Total) != 3 || got.Streaming != 0 {
		t.Fatalf("the last summary (%s) is not the last picture: three sources, none streaming", describeCounts(got))
	}
}

// A consumer that does not take what is queued within the grace of the end loses the lines and
// the events, and still gets the end: it is the only message that says how the session ended.
func TestTheEndOfASessionReachesAConsumerThatWasSlowerThanTheGrace(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)}, withoutRecorder())
	s := r.start()
	stream := r.waitStreams("a", 1)
	body := strings.Repeat("x", 512<<10)
	for range 12 {
		stream.Feed(body)
	}
	sched := r.sched()
	r.pollUntil("frames to queue behind the output", func() bool {
		if r.queued() == 0 {
			r.clock.Advance(BatchDelay)
		}
		return r.queued() >= 2
	})
	closed := make(chan error, 1)
	go func() { closed <- r.m.CloseSession(r.pctx(), s.ID) }()
	deadline := time.Now().Add(mustHappen)
	for finished := false; !finished; {
		select {
		case <-sched.done:
			finished = true
		default:
			if time.Now().After(deadline) {
				t.Fatal("the session did not finish")
			}
			r.clock.Advance(endGrace)
			runtime.Gosched()
		}
	}
	<-closed
	r.startRecorder() // the consumer comes back
	if ended := r.waitEvent("the end", EventSessionEnded, 1)[0]; ended.Cause != EndClosed {
		t.Fatalf("end %+v", ended)
	}
}
