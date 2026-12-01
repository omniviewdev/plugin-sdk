package logsv2

import (
	"slices"
	"testing"
	"time"
)

// defaultPlus is the default selection with sources pinned.
func defaultPlus(pinned ...string) SourceSelection {
	sel := DefaultSelection()
	for _, id := range pinned {
		sel.Include = append(sel.Include, SourceRef{ID: id})
	}
	return sel
}

func TestASourceStreamsItsLinesWithATableEntryForItsN(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.start()
	r.waitState("a", StateStreaming)
	stream := r.waitStreams("a", 1)
	stream.Feed(timestamped(1, 123456000, "first"), "no timestamp")
	r.waitPending(2)
	r.advance(BatchDelay)
	lines := r.waitLines("a", 2)
	if !slices.Equal(lines, []string{"first", "no timestamp"}) {
		t.Fatalf("lines %q", lines)
	}
	got := r.rec.allLines()
	if got[0].TS != micros(1, 123456000) || got[1].TS != 0 || got[0].N != got[1].N || got[0].N == 0 {
		t.Fatalf("lines %+v", got)
	}
	if entry := r.rec.table[got[0].N]; entry.Ref.ID != "a" || entry.Label != "a" || entry.Labels["pod"] != "a" {
		t.Fatalf("entry %+v", entry)
	}
}

func TestALineWaitsForItsBatchForTwentyMilliseconds(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.start()
	r.waitState("a", StateStreaming)
	stream := r.waitStreams("a", 1)
	stream.Feed("hello")
	r.waitPending(1)
	r.advance(BatchDelay - time.Millisecond)
	if n := r.rec.batchCount(); n != 0 {
		t.Fatalf("a batch went after 19 ms: %d", n)
	}
	r.advance(time.Millisecond)
	r.waitLines("a", 1)
	if n := r.rec.batchCount(); n != 1 {
		t.Fatalf("%d batches", n)
	}
}

func TestAnEventComesAfterTheLinesThatCameBeforeIt(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2)})
	r.start()
	r.waitState("a", StateStreaming)
	r.waitState("b", StateStreaming)
	stream := r.waitStreams("a", 1)
	stream.Feed("before the event")
	r.waitPending(1)
	renamed := src("b", 2)
	renamed.Label = "renamed"
	r.update(renamed) // a change of a selected source is an event
	r.sig.await(t, "the event", func() bool {
		info, _ := r.rec.stateOf("b")
		return info.Label == "renamed"
	})
	r.rec.mu.Lock()
	defer r.rec.mu.Unlock()
	lineAt, eventAt := -1, -1
	for i, f := range r.rec.frames {
		if f.Batch != nil && lineAt < 0 {
			lineAt = i
		}
		if f.Event != nil && f.Event.Type == EventSourceState && f.Event.Source.Label == "renamed" {
			eventAt = i
		}
	}
	if lineAt < 0 || eventAt < 0 || lineAt > eventAt {
		t.Fatalf("the line is frame %d, the event frame %d", lineAt, eventAt)
	}
}

// Rule 1.

func TestARankChangeNeverStopsAStream(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2)})
	r.start(withLimit(1))
	r.waitState("a", StateStreaming)
	a := r.kind.stream("a", 0)
	r.update(src("a", 9)) // a now ranks after b
	r.add(src("c", 3))
	r.sync()
	if a.Closed() {
		t.Fatal("a rank change stopped the stream")
	}
	if r.state("a") != StateStreaming || r.state("b") != StateWaiting || r.state("c") != StateWaiting {
		t.Fatalf("states a=%v b=%v c=%v", r.state("a"), r.state("b"), r.state("c"))
	}
	if len(r.kind.opened("a")) != 1 || len(r.kind.opened("b")) != 0 {
		t.Fatal("a rank change opened a source")
	}
}

// Rule 2.

func TestANewPinTakesAFreeSlotWithoutStoppingAnyone(t *testing.T) {
	r := newRig(t, []LogSource{src("a1", 1), src("a2", 2), src("p", 3, notDefault)})
	r.start(withLimit(3))
	r.waitState("a1", StateStreaming)
	r.waitState("a2", StateStreaming)
	r.updateSelection(defaultPlus("p"), 0)
	r.waitState("p", StateStreaming)
	if r.kind.stream("a1", 0).Closed() || r.kind.stream("a2", 0).Closed() {
		t.Fatal("a pin that found a free slot stopped a stream")
	}
}

func TestANewPinStopsTheLowestOrderedUnpinnedStreamWhenNoSlotIsFree(t *testing.T) {
	r := newRig(t, []LogSource{src("a1", 1), src("a2", 2), src("a3", 3)})
	r.start(withLimit(2))
	r.waitState("a1", StateStreaming)
	r.waitState("a2", StateStreaming)
	a2 := r.kind.stream("a2", 0)

	r.updateSelection(defaultPlus("a3"), 0)
	r.waitClosed(a2)
	r.waitState("a3", StateStreaming)
	if r.kind.stream("a1", 0).Closed() {
		t.Fatal("the highest-ordered stream was stopped")
	}
	if r.state("a2") != StateWaiting || r.state("a1") != StateStreaming || r.state("a3") != StateStreaming {
		t.Fatalf("states a1=%v a2=%v a3=%v", r.state("a1"), r.state("a2"), r.state("a3"))
	}

	// A second pin stops the one unpinned stream that is left.
	r.updateSelection(defaultPlus("a3", "a2"), 0)
	r.waitClosed(r.kind.stream("a1", 0))
	r.waitState("a2", StateStreaming)

	// A pin never stops a pin.
	a2Stream, a3 := r.kind.stream("a2", 1), r.kind.stream("a3", 0)
	r.updateSelection(defaultPlus("a3", "a2", "a1"), 0)
	r.sync()
	if a2Stream.Closed() || a3.Closed() || r.state("a1") != StateWaiting {
		t.Fatalf("a pin stopped a pin: a1=%v", r.state("a1"))
	}
}

// Rule 3.

func TestAFreeSlotGoesToTheWaitingSourceThatStreamsFirst(t *testing.T) {
	r := newRig(t, []LogSource{src("first", 5), src("second", 9), src("b", 1), src("c", 1)})
	r.start(withLimit(1), withSelection(SourceSelection{
		Rules:   []SourceRule{{}},
		Include: []SourceRef{{ID: "first"}, {ID: "second"}},
	}))
	r.waitState("first", StateStreaming)
	if len(r.kind.opened("second"))+len(r.kind.opened("b"))+len(r.kind.opened("c")) != 0 {
		t.Fatal("a source opened without a slot")
	}
	// The slot goes to a pin even though its rank is the worst, then by rank, then by id.
	r.kind.stream("first", 0).End(nil)
	r.waitState("second", StateStreaming)
	r.kind.stream("second", 0).End(nil)
	r.waitState("b", StateStreaming)
	r.kind.stream("b", 0).End(nil)
	r.waitState("c", StateStreaming)
	if got, want := r.kind.openOrder(), []string{"first", "second", "b", "c"}; !slices.Equal(got, want) {
		t.Fatalf("sources opened in the order %v, want %v", got, want)
	}
}

func TestStreamingOrderIsPinThenRankThenID(t *testing.T) {
	ref := func(id string) SourceRef { return SourceRef{ID: id} }
	cases := []struct {
		name         string
		aPin         bool
		aRank, bRank []int64
		aID, bID     string
		bPin         bool
		want         int
	}{
		{"a pin before a rank", true, []int64{9}, []int64{1}, "a", "b", false, -1},
		{"lower rank first", false, []int64{1}, []int64{2}, "b", "a", false, -1},
		{"rank is lexicographic", false, []int64{1, 9}, []int64{2, 0}, "b", "a", false, -1},
		{"a prefix is lower", false, []int64{1}, []int64{1, 0}, "b", "a", false, -1},
		{"no rank is lower", false, nil, []int64{1}, "b", "a", false, -1},
		{"ties go by id", false, []int64{1}, []int64{1}, "a", "b", false, -1},
		{"the same", false, []int64{1}, []int64{1}, "a", "a", false, 0},
	}
	for _, c := range cases {
		got := compareStreamingOrder(c.aPin, c.aRank, ref(c.aID), c.bPin, c.bRank, ref(c.bID))
		if got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
}

// Rule 4.

func TestLoweringTheLimitStopsUnpinnedSourcesLowestFirstThenPins(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2), src("c", 3)})
	r.start(withLimit(3), withSelection(defaultPlus("a", "b")))
	for _, id := range []string{"a", "b", "c"} {
		r.waitState(id, StateStreaming)
	}
	// 3 -> 2 stops the unpinned c; 2 -> 1 stops the lowest-ordered pin, b.
	r.updateSelection(defaultPlus("a", "b"), 2)
	r.waitClosed(r.kind.stream("c", 0))
	if r.kind.stream("b", 0).Closed() {
		t.Fatal("a pin was stopped while an unpinned source was left to stop")
	}
	r.updateSelection(defaultPlus("a", "b"), 1)
	r.waitClosed(r.kind.stream("b", 0))
	if r.kind.stream("a", 0).Closed() {
		t.Fatal("the highest-ordered pin was stopped")
	}
	if r.state("b") != StateWaiting || r.state("c") != StateWaiting {
		t.Fatalf("stopped sources are %v and %v, want waiting", r.state("b"), r.state("c"))
	}
	if got := r.holders(); got != 1 {
		t.Fatalf("%d sources hold a slot, want 1", got)
	}
}

func TestAStoppedSourceKeepsItsResumePointAndGoesOnFromItWhenItGetsASlotAgain(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2)})
	r.start(withLimit(2))
	// The lines of b are awaited as pending in the batch, and every event sends the batch that is
	// being built, ahead of itself: a, which may open after b's lines have come, would send them. The
	// session is ready when both have opened, and no event is on its way then.
	r.waitEvent("the session to be ready", EventSessionReady, 1)
	b := r.waitStreams("b", 1)
	b.Feed(timestamped(5, 0, "one"), timestamped(7, 500000, "two"), timestamped(7, 500000, "three"))
	r.waitPending(3)
	r.advance(BatchDelay)
	r.waitLines("b", 3)

	r.updateSelection(DefaultSelection(), 1) // b is the lowest-ordered and is stopped
	r.waitClosed(b)
	r.updateSelection(DefaultSelection(), 2)
	r.waitOpens("b", 2)
	resume := r.kind.opened("b")[1].Resume
	if resume == nil || !resume.After.Equal(time.UnixMicro(micros(7, 500000))) || resume.SkipAt != 2 {
		t.Fatalf("second opening resumes %+v, want after 7.5 s skipping 2", resume)
	}
}

// Rule 5.

func TestARemovedWaitingSourceLeavesTheQueue(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2), src("c", 3)})
	r.start(withLimit(1))
	r.waitState("a", StateStreaming)
	r.remove("b")
	if r.state("b") == StateWaiting {
		t.Fatal("a removed source still waits")
	}
	r.kind.stream("a", 0).End(nil)
	r.waitState("c", StateStreaming)
	if len(r.kind.opened("b")) != 0 {
		t.Fatal("a removed source was opened")
	}
}

func TestASlotIsFreeOnlyWhenItsReaderHasReturned(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2, notDefault)})
	release := r.kind.holdClose("a")
	t.Cleanup(release)
	r.start(withLimit(1))
	r.waitState("a", StateStreaming)
	a := r.kind.stream("a", 0)

	r.updateSelection(defaultPlus("b"), 0) // the pin b takes a's slot
	r.waitClosed(a)
	r.sync()
	if len(r.kind.opened("b")) != 0 {
		t.Fatal("a source took a slot whose reader had not returned")
	}
	release()
	r.waitState("b", StateStreaming)
	if r.state("a") != StateWaiting {
		t.Fatalf("a is %v, want waiting", r.state("a"))
	}
}

func TestASourceThatIsSelectedAgainWhileItsReaderIsReturningWaitsForItsSlot(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2)})
	release := r.kind.holdClose("b")
	t.Cleanup(release)
	r.start()
	r.waitState("b", StateStreaming)
	b := r.kind.stream("b", 0)

	r.updateSelection(SourceSelection{Rules: []SourceRule{{Text: "a"}}}, 0) // b is turned off
	r.waitClosed(b)
	r.updateSelection(DefaultSelection(), 0) // and on again, while its reader is still returning
	if got := r.state("b"); got != StateWaiting {
		t.Fatalf("b is %v, want waiting", got)
	}
	release()
	r.waitOpens("b", 2)
	r.waitState("b", StateStreaming)
}
