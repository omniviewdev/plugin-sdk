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
// replaces it before the source reopened, its reason is not shown for the next one. A source that
// waits for its start, behind the start rate, has not reopened.
func TestTheReasonOfAnInstanceThatWasReplacedBeforeTheSourceReopenedIsNotShownForTheNextOne(t *testing.T) {
	r := newRig(t, manySources(11))
	r.start(withLimit(11))
	r.waitTotalOpens(StartBurst) // s01 to s10 open at once; s11 waits for its start
	r.waitStreams("s01", 1).End(nil)
	r.waitState("s01", StateEnded)
	r.send(SourceEvent{Type: SourceUpdated, Source: src("s01", 1, withInstance("i-v2")), Reason: "OOMKilled"})
	r.update(src("s01", 1, withInstance("i-v3"))) // replaces i-v2 before s01 reopens
	if got := r.state("s01"); got != StateConnecting {
		t.Fatalf("s01 is %v, want connecting: it waits for a start", got)
	}
	r.advance(StartInterval)
	second := r.waitStreams("s01", 2)
	r.deliver("s01", second, lineAt(5, 0, "new"))
	if got, want := r.rec.texts("s01"), []string{"restarted", "new"}; !slices.Equal(got, want) {
		t.Fatalf("lines %q, want %q", got, want)
	}
}

// An instance that a source in its backoff opens at once shows its own reason, and the next one its own.
func TestEachInstanceOfASourceInItsBackoffShowsItsOwnReason(t *testing.T) {
	r := newRig(t, []LogSource{src("s", 1)})
	r.start()
	r.waitState("s", StateStreaming)
	first := r.waitStreams("s", 1)
	r.deliver("s", first, lineAt(1, 0, "old"))
	first.End(errors.New("connection reset"))
	r.waitState("s", StateReconnecting)
	r.send(SourceEvent{Type: SourceUpdated, Source: src("s", 1, withInstance("i-v2")), Reason: "OOMKilled"})
	second := r.waitStreams("s", 2)
	r.deliver("s", second, lineAt(5, 0, "second"))
	r.send(SourceEvent{Type: SourceUpdated, Source: src("s", 1, withInstance("i-v3")), Reason: "Error, exit code 1"})
	second.End(nil)
	third := r.waitStreams("s", 3)
	r.deliver("s", third, lineAt(9, 0, "third"))
	want := []string{"old", "restarted: OOMKilled", "second", "restarted: Error, exit code 1", "third"}
	if got := r.rec.texts("s"); !slices.Equal(got, want) {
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

// A source in its backoff holds its slot and has no stream. A plugin that reports a new instance of
// it says that what the backoff waits for, the container that was to be started, is there: the new
// instance opens at once, as far as the start rate allows, and not when the backoff ends. It opens
// as a restart does, from its start, behind a line that carries the plugin's reason.

func TestANewInstanceOfASourceInItsBackoffOpensAtOnceAndNotWhenTheBackoffEnds(t *testing.T) {
	r := newRig(t, []LogSource{src("s", 1)}, withJitter(func(time.Duration) time.Duration { return ReconnectMaxDelay }))
	startedAt := r.clock.Now()
	r.start()
	r.waitState("s", StateStreaming)
	first := r.waitStreams("s", 1)
	r.deliver("s", first, lineAt(1, 0, "old"))
	first.End(errors.New("connection reset")) // the container exits and waits to be started again
	r.waitState("s", StateReconnecting)
	if d := r.waitRetry("s"); d != ReconnectMaxDelay {
		t.Fatalf("backoff %v, want %v", d, ReconnectMaxDelay)
	}

	r.send(SourceEvent{Type: SourceUpdated, Source: src("s", 1, withInstance("i-v2")), Reason: "OOMKilled, exit code 137"})
	if got := r.state("s"); got == StateReconnecting {
		t.Fatalf("s waits for its backoff after the plugin reported a new instance of it")
	}
	// The fake clock has not moved towards the end of the backoff: only the start rate is in the way.
	r.waitOpens("s", 2)
	second := r.kind.opened("s")[1]
	if second.Source.Instance != "i-v2" || second.Resume != nil || second.TailLines != 0 {
		t.Fatalf("second opening %+v: a new instance opens from its start", second)
	}
	next := r.waitStreams("s", 2)
	r.deliver("s", next, lineAt(5, 0, "new"))
	if got, want := r.rec.texts("s"), []string{"old", "restarted: OOMKilled, exit code 137", "new"}; !slices.Equal(got, want) {
		t.Fatalf("lines %q, want %q", got, want)
	}
	if elapsed := r.clock.Now().Sub(startedAt); elapsed >= ReconnectMaxDelay {
		t.Fatalf("the new instance was read %v into the fake clock, after the backoff it did not wait for", elapsed)
	}

	// The backoff is over for good: the source does not open again when it was due.
	r.advance(ReconnectMaxDelay)
	if n := len(r.kind.opened("s")); n != 2 || r.state("s") != StateStreaming {
		t.Fatalf("s was opened %d times and is %v after the backoff it had left", n, r.state("s"))
	}
}

func TestANewInstanceOfASourceInItsBackoffOpensAsTheStartRateAllows(t *testing.T) {
	r := newRig(t, manySources(11), withJitter(func(time.Duration) time.Duration { return ReconnectMaxDelay }))
	r.start(withLimit(11))
	r.waitTotalOpens(StartBurst) // s01 to s10 open at once; s11 waits for its start
	r.waitStreams("s01", 1).End(errors.New("connection reset"))
	r.waitState("s01", StateReconnecting)
	if d := r.waitRetry("s01"); d != ReconnectMaxDelay {
		t.Fatalf("backoff %v, want %v", d, ReconnectMaxDelay)
	}

	r.update(src("s01", 1, withInstance("i-v2")))
	if got := r.state("s01"); got != StateConnecting {
		t.Fatalf("s01 is %v, want connecting: it waits for a start, not for its backoff", got)
	}
	r.advance(StartInterval - time.Millisecond)
	if n := len(r.kind.opened("s01")); n != 1 {
		t.Fatalf("s01 was opened %d times before the start rate allowed it", n)
	}
	r.advance(time.Millisecond)
	r.waitOpens("s01", 2)
	if got := r.kind.opened("s01")[1].Source.Instance; got != "i-v2" {
		t.Fatalf("s01 opened its instance %q", got)
	}
	if n := len(r.kind.opened("s11")); n != 0 {
		t.Fatalf("s11 was opened ahead of s01, which streams first")
	}
	r.advance(StartInterval)
	r.waitOpens("s11", 1)
}

// A resume point belongs to the instance it was taken from: a new instance of a source that waits
// to open its tail opens from its start, as a restart, and neither asks for a tail nor says that
// lines may be missing.
func TestANewInstanceOfASourceThatWaitsToOpenItsTailOpensAsARestart(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.kind.onOpen = func(_ *types.PluginContext, _ OpenRequest, attempt int) (io.ReadCloser, error) {
		if attempt == 2 { // the tail opening that follows the resume that was cut
			return nil, errors.New("connection reset")
		}
		return nil, nil
	}
	r.start(withTail(100))
	r.waitState("a", StateStreaming)
	first := r.waitStreams("a", 1)
	r.deliver("a", first, lineAt(5, 0, "five"))
	second := r.breakAndReconnect("a", first, 2)
	old := make([]string, ResumeMaxLines+1)
	for i := range old {
		old[i] = lineAt(1, i, "old")
	}
	second.Feed(old...)
	r.pollUntil("a to wait for the next try of its tail", func() bool {
		return len(r.kind.opened("a")) == 3 && r.state("a") == StateReconnecting
	})

	r.send(SourceEvent{Type: SourceUpdated, Source: src("a", 1, withInstance("i-v2")), Reason: "OOMKilled"})
	r.waitOpens("a", 4)
	if fourth := r.kind.opened("a")[3]; fourth.Source.Instance != "i-v2" || fourth.Resume != nil || fourth.TailLines != 0 {
		t.Fatalf("fourth opening %+v: a new instance opens from its start", fourth)
	}
	stream := r.waitStreams("a", 3)
	r.deliver("a", stream, lineAt(9, 0, "new"))
	if got, want := r.rec.texts("a"), []string{"five", "restarted: OOMKilled", "new"}; !slices.Equal(got, want) {
		t.Fatalf("lines %q, want %q", got, want)
	}
}

// What an update that is not a new instance does to a backoff: nothing.

func TestAnUpdateThatKeepsTheInstanceNeitherResetsNorShortensTheBackoff(t *testing.T) {
	r := newRig(t, []LogSource{src("s", 1)})
	r.start()
	r.waitState("s", StateStreaming)
	r.waitStreams("s", 1).End(errors.New("connection reset"))
	r.waitState("s", StateReconnecting)
	if d := r.waitRetry("s"); d != time.Second {
		t.Fatalf("backoff %v, want 1s", d)
	}
	r.advance(400 * time.Millisecond)

	relabelled := src("s", 1)
	relabelled.Label = "renamed"
	r.update(relabelled)
	reranked := src("s", 2)
	reranked.Label = "renamed again"
	r.update(reranked)
	if d := r.waitRetry("s"); d != 600*time.Millisecond || r.state("s") != StateReconnecting {
		t.Fatalf("%v to go and %v after two updates that kept the instance, want 600ms and reconnecting", d, r.state("s"))
	}
	r.advance(599 * time.Millisecond)
	if n := len(r.kind.opened("s")); n != 1 {
		t.Fatalf("s was opened %d times before its backoff was over", n)
	}
	r.advance(time.Millisecond)
	r.waitOpens("s", 2)
}

// The instance of an opening that failed is not the one the source opened last, and an update that
// repeats it is not a new instance either.
func TestAnUpdateThatRepeatsTheInstanceOfAnOpeningThatFailedDoesNotShortenItsBackoff(t *testing.T) {
	r := newRig(t, []LogSource{src("s", 1)})
	r.kind.onOpen = func(_ *types.PluginContext, req OpenRequest, _ int) (io.ReadCloser, error) {
		if req.Source.Instance == "i-v2" {
			return nil, errors.New("container is waiting to start")
		}
		return nil, nil
	}
	r.start()
	r.waitState("s", StateStreaming)
	first := r.waitStreams("s", 1)
	r.deliver("s", first, lineAt(1, 0, "old"))
	first.End(errors.New("connection reset"))
	r.waitState("s", StateReconnecting)

	r.update(src("s", 1, withInstance("i-v2"))) // opens at once, and fails
	r.waitOpens("s", 2)
	r.pollUntil("s to wait for its second try", func() bool { return r.state("s") == StateReconnecting })
	if d := r.waitRetry("s"); d != 2*time.Second {
		t.Fatalf("backoff %v, want 2s: the second failure in a row", d)
	}
	r.advance(time.Second)
	repeated := src("s", 1, withInstance("i-v2"))
	repeated.Label = "renamed"
	r.update(repeated)
	if n := len(r.kind.opened("s")); n != 2 {
		t.Fatalf("s was opened %d times: an update that repeated the instance ended the backoff", n)
	}
	if d := r.waitRetry("s"); d != time.Second {
		t.Fatalf("%v to go after an update that repeated the instance, want 1s", d)
	}
	r.advance(time.Second - time.Millisecond)
	if n := len(r.kind.opened("s")); n != 2 {
		t.Fatalf("s was opened %d times before its backoff was over", n)
	}
	r.advance(time.Millisecond)
	r.waitOpens("s", 3)
}

// A new instance of a source that waits for a start, or for a slot, goes the way it always went:
// the source keeps its place, and opens, once, with the new instance when it is its turn.

func TestANewInstanceOfASourceThatWaitsForItsStartOpensOnceAtItsStart(t *testing.T) {
	r := newRig(t, manySources(11))
	r.start(withLimit(11))
	r.waitTotalOpens(StartBurst)
	if got := r.state("s11"); got != StateConnecting {
		t.Fatalf("s11 is %v, want connecting", got)
	}
	r.update(src("s11", 11, withInstance("i-v2")))
	r.advance(StartInterval)
	r.waitOpens("s11", 1)
	r.advance(time.Second)
	got := r.kind.opened("s11")
	if len(got) != 1 || got[0].Source.Instance != "i-v2" {
		t.Fatalf("s11 was opened %d times: %+v", len(got), got)
	}
}

func TestANewInstanceOfAWaitingSourceWaitsForItsSlotAndOpensOnce(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("w", 2)})
	r.start(withLimit(1))
	r.waitState("a", StateStreaming)
	r.update(src("w", 2, withInstance("i-v2")))
	if got := r.state("w"); got != StateWaiting || len(r.kind.opened("w")) != 0 {
		t.Fatalf("w is %v after %d openings, want waiting", got, len(r.kind.opened("w")))
	}
	r.kind.stream("a", 0).End(nil)
	r.waitOpens("w", 1)
	r.advance(time.Second)
	got := r.kind.opened("w")
	if len(got) != 1 || got[0].Source.Instance != "i-v2" {
		t.Fatalf("w was opened %d times: %+v", len(got), got)
	}
}
