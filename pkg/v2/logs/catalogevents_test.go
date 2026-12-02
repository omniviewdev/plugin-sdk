package logsv2

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

// Rule 11 and the events of the catalog.

func summaries(r *rig) []Summary {
	var out []Summary
	for _, e := range r.rec.eventsOf(EventSummary) {
		out = append(out, e.Summary)
	}
	return out
}

func TestCatalogChangesReachTheViewAsOneSummaryEventInEvery250Milliseconds(t *testing.T) {
	r := newRig(t, nil)
	r.start()
	// The first change is reported at once; the next ones wait for the window to pass.
	r.add(src("a", 1, notDefault))
	r.waitEvent("the first summary", EventSummary, 1)
	r.add(src("b", 2, notDefault))
	r.add(src("c", 3, notDefault))
	r.advance(SummaryInterval - time.Millisecond)
	r.sync()
	if n := len(summaries(r)); n != 1 {
		t.Fatalf("%d summaries inside the window, want 1", n)
	}
	r.advance(time.Millisecond)
	got := r.waitEvent("the second summary", EventSummary, 2)
	if last := got[1].Summary; known(last.Total) != 3 || known(last.Selected) != 0 {
		t.Fatalf("summary %s, want the three sources", describeCounts(last))
	}
	// Quiet again: no event without a change.
	r.advance(10 * SummaryInterval)
	if n := len(summaries(r)); n != 2 {
		t.Fatalf("%d summaries for no change", n)
	}
}

func TestOnlyASelectedSourceGetsAnEventForItsState(t *testing.T) {
	r := newRig(t, nil)
	r.start()
	r.add(src("quiet", 1, notDefault))
	r.add(src("loud", 2))
	r.waitState("loud", StateStreaming)
	renamed := src("quiet", 1, notDefault)
	renamed.Label = "renamed"
	r.update(renamed)
	r.sync()
	if _, ok := r.rec.stateOf("quiet"); ok {
		t.Fatal("a source that is not selected got an event")
	}

	// A source that leaves the selection is told of once more, so the view can drop it.
	r.updateSelection(SourceSelection{Rules: []SourceRule{{Text: "nothing"}}}, 0)
	r.sig.await(t, "loud to be available", func() bool {
		info, _ := r.rec.stateOf("loud")
		return info.State == StateAvailable && !info.Selected
	})
}

func TestAnAddedEventForAKnownSourceIsAnUpdateAndAnUpdatedEventForAnUnknownOneIsAnAdd(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1, notDefault)})
	r.start()
	changed := src("a", 1, notDefault)
	changed.Label = "A, renamed"
	r.send(SourceEvent{Type: SourceAdded, Source: changed})
	r.send(SourceEvent{Type: SourceUpdated, Source: src("b", 2, notDefault)})
	if got := r.info("a").Label; got != "A, renamed" {
		t.Fatalf("label %q", got)
	}
	if got := r.summary(); known(got.Total) != 2 {
		t.Fatalf("summary %s", describeCounts(got))
	}
}

func TestNewMatchingSourcesJoinWhileUnderTheLimitAndAFixedSelectionStaysFixed(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.start(withLimit(2))
	r.waitState("a", StateStreaming)
	r.add(src("b", 2))
	r.waitState("b", StateStreaming)
	r.add(src("c", 3)) // matches, and the limit is reached: it waits
	if got := r.info("c"); got.State != StateWaiting || got.WaitingReason != WaitingLimit || !got.Selected {
		t.Fatalf("c: %+v", got)
	}

	// A selection that names its sources is fixed: sources that join later are not in it.
	r2 := newRig(t, []LogSource{src("a", 1)})
	r2.start(withSelection(SourceSelection{Include: []SourceRef{{ID: "a"}}}))
	r2.waitState("a", StateStreaming)
	r2.add(src("b", 2))
	if got := r2.info("b"); got.Selected || got.State != StateAvailable {
		t.Fatalf("b joined a fixed selection: %+v", got)
	}
}

func TestASourceThatStopsMatchingLeavesTheSelectionUnlessItIsPinned(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2)})
	r.start(withSelection(defaultPlus("b")))
	r.waitState("a", StateStreaming)
	r.waitState("b", StateStreaming)
	a, b := r.kind.stream("a", 0), r.kind.stream("b", 0)
	r.update(src("a", 1, notDefault))
	r.update(src("b", 2, notDefault))
	r.waitClosed(a)
	if b.Closed() || r.state("b") != StateStreaming || r.state("a") != StateAvailable {
		t.Fatalf("a %v, b %v closed %v", r.state("a"), r.state("b"), b.Closed())
	}
}

func TestAPinForASourceThatIsNotInTheCatalogYetTakesEffectWhenItJoins(t *testing.T) {
	r := newRig(t, nil)
	r.start(withSelection(SourceSelection{Include: []SourceRef{{ID: "late"}}}))
	r.add(src("late", 1, notDefault))
	r.waitState("late", StateStreaming)
	if got := r.info("late"); !got.Pinned || !got.Selected {
		t.Fatalf("late: %+v", got)
	}
}

func TestARemovedSourceIsKeptInTheCatalogAndComesBackWhenItIsAddedAgain(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.start()
	r.waitState("a", StateStreaming)
	stream := r.waitStreams("a", 1)
	r.deliver("a", stream, lineAt(3, 0, "three"))
	r.remove("a")
	r.waitClosed(stream)
	if got := r.info("a"); got.State != StateRemoved {
		t.Fatalf("a is %v", got.State)
	}
	if known(r.summary().Total) != 0 {
		t.Fatal("a removed source is counted in the catalog")
	}
	if page, _ := r.m.ListSources(r.pctx(), r.snapshot().ID, ListSourcesRequest{}); len(page.Sources) != 0 {
		t.Fatal("a removed source is listed unless asked for")
	}
	r.flushUntil("a", 2) // the line of the removal goes with the event that reports it, to the consumer
	if got := r.rec.texts("a"); len(got) != 2 || got[1] != "removed" {
		t.Fatalf("lines %q: the removal is a line after the last one", got)
	}
	r.add(src("a", 1))
	r.waitOpens("a", 2)
	if req := r.kind.opened("a")[1]; req.Resume == nil {
		t.Fatal("a source that came back did not resume")
	}
}

// What a source had read when the resolver removed it is delivered, ahead of the line that says it
// was removed: the last lines of a pod that was deleted are the ones that say why. The reader had
// handed its lines over, so they are queued for the scheduler when the removal comes; the test
// holds the scheduler inside a call until they are, and then has it apply the removal.
func TestTheLinesASourceHadReadWhenItWasRemovedComeBeforeTheLineThatSaysItWasRemoved(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.start()
	r.waitState("a", StateStreaming)
	stream := r.waitStreams("a", 1)
	sched := r.sched()

	held, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- sched.call(func() {
			close(held)
			<-release
			sched.handleEvent(SourceEvent{Type: SourceRemoved, Source: LogSource{ID: "a"}, Reason: "pod deleted"}, true)
		})
	}()
	<-held
	stream.FeedRaw([]byte("one\ntwo\n")) // both lines are read together, and handed over in one chunk
	r.pollUntil("the reader to hand over its lines", func() bool { return len(sched.in) > 0 })
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	r.advance(BatchDelay)
	r.sig.await(t, "the line of the removal", func() bool { return slices.Contains(r.rec.texts("a"), "removed: pod deleted") })
	want := []string{"one", "two", "removed: pod deleted"}
	if got := r.rec.texts("a"); !slices.Equal(got, want) {
		t.Fatalf("lines %q, want %q", got, want)
	}
	lines := r.rec.allLines()
	if lines[0].N == 0 || lines[0].N != lines[1].N || lines[1].N != lines[2].N || lines[2].Origin != LogLineOriginSystem {
		t.Fatalf("lines %+v: the line of the removal belongs to the n of the lines it follows", lines)
	}
	if got := r.info("a").State; got != StateRemoved {
		t.Fatalf("a is %v", got)
	}
	// The credit that the lines held is given back once, when their batch has gone.
	r.pollUntil("the credit of the lines to be given back", func() bool {
		sched.flow.mu.Lock()
		defer sched.flow.mu.Unlock()
		return sched.flow.used == 0
	})
}

func TestTheCatalogKeepsAThousandRemovedSourcesAndEveryPinnedOne(t *testing.T) {
	const total = MaxRemovedEntries + 2
	r := newRig(t, nil)
	r.start(withSelection(SourceSelection{Include: []SourceRef{{ID: "r0000"}}}))
	ids := make([]string, total)
	for i := range ids {
		ids[i] = fmt.Sprintf("r%04d", i)
		r.add(src(ids[i], int64(i), notDefault, func(s *LogSource) { s.Instance = "" }))
	}
	for _, id := range ids {
		r.remove(id)
	}
	var kept []string
	cursor := ""
	for {
		page, err := r.m.ListSources(r.pctx(), r.snapshot().ID, ListSourcesRequest{States: []SourceState{StateRemoved}, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, info := range page.Sources {
			kept = append(kept, info.Ref.ID)
		}
		if cursor = page.Next; cursor == "" {
			break
		}
	}
	// r0000 is pinned and stays; of the others the oldest one, r0001, was forgotten.
	if len(kept) != MaxRemovedEntries+1 || kept[0] != "r0000" || kept[1] != "r0002" || kept[len(kept)-1] != fmt.Sprintf("r%04d", total-1) {
		t.Fatalf("%d removed sources are kept: %v ... %v", len(kept), kept[:min(3, len(kept))], kept[max(0, len(kept)-2):])
	}
}
