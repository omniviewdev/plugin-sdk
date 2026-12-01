package logsv2

import (
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

// Rule 6.

func TestASourceWithoutAnInstanceIsPendingAndTakesNoSlot(t *testing.T) {
	r := newRig(t, []LogSource{src("p", 1, withInstance("")), src("a", 2)})
	r.start(withLimit(1))
	r.waitState("a", StateStreaming)
	if r.state("p") != StatePending || len(r.kind.opened("p")) != 0 {
		t.Fatalf("p is %v after %d openings", r.state("p"), len(r.kind.opened("p")))
	}
	if sum := r.summary(); known(sum.Pending) != 1 || sum.Streaming != 1 {
		t.Fatalf("summary %s", describeCounts(sum))
	}
	// An instance makes it openable: it waits for a slot like any source.
	r.update(src("p", 1, withInstance("i-1")))
	if r.state("p") != StateWaiting {
		t.Fatalf("p is %v, want waiting", r.state("p"))
	}
	r.kind.stream("a", 0).End(nil)
	r.waitState("p", StateStreaming)
}

func TestASourceThatIsNotReadyWhenOpenedIsPendingAndTakesNoSlot(t *testing.T) {
	r := newRig(t, []LogSource{src("s", 1), src("w", 2)})
	r.kind.onOpen = func(_ *types.PluginContext, req OpenRequest, attempt int) (io.ReadCloser, error) {
		if req.Ref.ID == "s" && attempt == 0 {
			return nil, ErrSourceNotReady
		}
		return nil, nil
	}
	r.start(withLimit(1))
	// s gives its slot back, and no failure is counted against it.
	r.waitState("s", StatePending)
	r.waitState("w", StateStreaming)
	if sum := r.summary(); known(sum.Failed) != 0 || known(sum.Pending) != 1 {
		t.Fatalf("summary %s", describeCounts(sum))
	}
	// Another description of the source asks for another try.
	r.kind.stream("w", 0).End(nil)
	r.waitState("w", StateEnded)
	r.update(src("s", 1))
	r.waitState("s", StateStreaming)
	if len(r.kind.opened("s")) != 2 {
		t.Fatalf("s was opened %d times, want 2", len(r.kind.opened("s")))
	}
}

func TestANewInstanceOpensAnEndedSourceFromItsStart(t *testing.T) {
	r := newRig(t, []LogSource{src("s", 1)})
	r.start()
	r.waitState("s", StateStreaming)
	first := r.waitStreams("s", 1)
	first.Feed(timestamped(1, 0, "old"))
	r.waitPending(1)
	first.End(nil)
	r.waitState("s", StateEnded)

	// The same instance with another label does not open it again.
	relabelled := src("s", 1)
	relabelled.Label = "renamed"
	r.update(relabelled)
	r.sync()
	if len(r.kind.opened("s")) != 1 || r.state("s") != StateEnded {
		t.Fatalf("an update that kept the instance reopened the source: %d openings, %v", len(r.kind.opened("s")), r.state("s"))
	}

	r.update(src("s", 1, withInstance("i-v2")))
	r.waitOpens("s", 2)
	second := r.kind.opened("s")[1]
	if second.Source.Instance != "i-v2" || second.Resume != nil || second.TailLines != 0 {
		t.Fatalf("second opening %+v: a new instance opens from its start", second)
	}
	r.waitState("s", StateStreaming)
}

func TestANewInstanceOfAStreamingSourceWaitsForItsReaderThenOpensAfterASystemLine(t *testing.T) {
	r := newRig(t, []LogSource{src("s", 1), src("w", 2)})
	r.start(withLimit(1))
	r.waitState("s", StateStreaming)
	old := r.waitStreams("s", 1)
	old.Feed(timestamped(1, 0, "from the old instance"))
	r.waitPending(1)

	r.send(SourceEvent{Type: SourceUpdated, Source: src("s", 1, withInstance("i-v2")), Reason: "OOMKilled, exit code 137"})
	r.sync()
	if len(r.kind.opened("s")) != 1 || old.Closed() {
		t.Fatal("the new instance did not wait for the current reader to finish")
	}

	old.End(nil)
	r.waitOpens("s", 2)
	second := r.kind.opened("s")[1]
	if second.Source.Instance != "i-v2" || second.Resume != nil || second.TailLines != 0 {
		t.Fatalf("second opening %+v: a new instance opens from its start", second)
	}
	if len(r.kind.opened("w")) != 0 {
		t.Fatal("the restart gave up the slot of the source")
	}
	next := r.waitStreams("s", 2)
	next.Feed(timestamped(2, 0, "from the new instance"))
	r.waitPending(1) // the old line and the marker went with the event that the restart caused
	r.advance(BatchDelay)
	r.waitLines("s", 3)

	lines := r.rec.allLines()
	var s []recLine
	for _, l := range lines {
		if l.Ref.ID == "s" {
			s = append(s, l)
		}
	}
	if len(s) != 3 {
		t.Fatalf("lines %+v", s)
	}
	marker := s[1]
	if marker.Origin != LogLineOriginSystem || !strings.Contains(marker.Text, "OOMKilled, exit code 137") ||
		!strings.Contains(marker.Text, "restarted") {
		t.Errorf("marker %+v", marker)
	}
	if s[0].N == s[1].N || s[1].N != s[2].N {
		t.Errorf("n of the old line %d, of the marker %d, of the new line %d: a new instance has a new n", s[0].N, s[1].N, s[2].N)
	}
	if s[0].Text != "from the old instance" || s[2].Text != "from the new instance" || s[2].Origin != LogLineOriginCurrent {
		t.Errorf("lines %+v", s)
	}
}

// The marker of a restart is written when the new instance opens, whatever the old stream did
// first: it ended, it broke, or the source was waiting for a slot.
func TestANewInstanceThatArrivesAfterTheOldStreamEndedWritesItsRestartLine(t *testing.T) {
	r := newRig(t, []LogSource{src("s", 1)})
	r.start()
	r.waitState("s", StateStreaming)
	first := r.waitStreams("s", 1)
	r.deliver("s", first, lineAt(1, 0, "old"))
	first.End(nil) // the container exits: its stream ends before the new instance is announced
	r.waitState("s", StateEnded)
	r.send(SourceEvent{Type: SourceUpdated, Source: src("s", 1, withInstance("i-v2")), Reason: "OOMKilled, exit code 137"})
	second := r.waitStreams("s", 2)
	r.deliver("s", second, lineAt(5, 0, "new"))
	if got, want := r.rec.texts("s"), []string{"old", "restarted: OOMKilled, exit code 137", "new"}; !slices.Equal(got, want) {
		t.Fatalf("lines %q, want %q", got, want)
	}
	lines := r.rec.allLines()
	if lines[0].N == lines[1].N || lines[1].N != lines[2].N {
		t.Fatalf("n of the old line %d, of the marker %d, of the new line %d", lines[0].N, lines[1].N, lines[2].N)
	}
}

// The reason that came with an instance is the reason of that instance: when another instance
// replaces it before the source reopened, its reason is not shown for the next one.
func TestTheReasonOfAnInstanceThatWasReplacedBeforeTheSourceReopenedIsNotShownForTheNextOne(t *testing.T) {
	r := newRig(t, []LogSource{src("s", 1)})
	r.start()
	r.waitState("s", StateStreaming)
	first := r.waitStreams("s", 1)
	r.deliver("s", first, lineAt(1, 0, "old"))
	first.End(errors.New("connection reset"))
	r.waitState("s", StateReconnecting)
	r.send(SourceEvent{Type: SourceUpdated, Source: src("s", 1, withInstance("i-v2")), Reason: "OOMKilled"})
	r.update(src("s", 1, withInstance("i-v3"))) // replaces i-v2 before the source reopens
	r.advance(r.waitRetry("s"))
	second := r.waitStreams("s", 2)
	r.deliver("s", second, lineAt(5, 0, "new"))
	if got, want := r.rec.texts("s"), []string{"old", "restarted", "new"}; !slices.Equal(got, want) {
		t.Fatalf("lines %q, want %q", got, want)
	}
}

// Rule 6 holds for a source that already has a slot: when its instance goes empty it is pending
// and keeps no slot, whether its stream is running, broke, or waits for a retry.
func TestASourceWhoseInstanceWentEmptyWhileItStreamedIsPendingWhenItsStreamBreaks(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("w", 2)})
	r.start(withLimit(1))
	r.waitState("a", StateStreaming)
	stream := r.waitStreams("a", 1)
	r.update(src("a", 1, withInstance("")))
	stream.End(errors.New("connection reset"))
	r.sig.await(t, "a to leave streaming", func() bool {
		info, _ := r.rec.stateOf("a")
		return info.State != StateStreaming
	})
	r.advance(time.Hour)
	if got := r.state("a"); got != StatePending {
		t.Fatalf("a is %v after %d openings, want pending", got, len(r.kind.opened("a")))
	}
	r.waitState("w", StateStreaming) // the slot of a is free; w opens on its own goroutine
	// An instance makes it openable again.
	r.update(src("a", 1, withInstance("i-2")))
	if got := r.state("a"); got != StateWaiting {
		t.Fatalf("a is %v, want waiting for a slot", got)
	}
}

func TestASourceInItsBackoffWhoseInstanceWentEmptyIsPendingAndGivesUpItsSlot(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("w", 2)})
	r.start(withLimit(1))
	r.waitState("a", StateStreaming)
	r.kind.stream("a", 0).End(errors.New("connection reset"))
	r.waitState("a", StateReconnecting)
	r.update(src("a", 1, withInstance("")))
	r.advance(time.Hour)
	if got := r.state("a"); got != StatePending {
		t.Fatalf("a is %v after %d openings, want pending", got, len(r.kind.opened("a")))
	}
	if got := r.summary(); got.Streaming != 1 || known(got.Pending) != 1 {
		t.Fatalf("summary %s", describeCounts(got))
	}
}
