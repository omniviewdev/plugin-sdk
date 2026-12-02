package logsv2

import (
	"errors"
	"slices"
	"testing"
)

// Replay markers: the plugin says which lines of a stream the source already held when it
// opened, and when they are all delivered.

func caughtUpEvents(r *rig, id string) int {
	n := 0
	for _, e := range r.rec.eventsOf(EventSourceCaughtUp) {
		if e.Ref.ID == id {
			n++
		}
	}
	return n
}

func replayFlags(r *rig, id string) []bool {
	var out []bool
	for _, l := range r.rec.allLines() {
		if l.Ref.ID == id && l.Origin == LogLineOriginCurrent {
			out = append(out, l.Replay)
		}
	}
	return out
}

func TestTheLinesOfAReplayAreFlaggedAndACaughtUpEventFollowsTheLastOfThem(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)}, withReplayCount())
	r.kind.count = func(OpenRequest) (int64, error) { return 2, nil }
	s := r.start(withReplayMarkers())
	if !s.ReplayMarkers {
		t.Fatal("the plugin did not accept the request for replay markers")
	}
	r.waitState("a", StateStreaming)
	stream := r.waitStreams("a", 1)
	r.deliver("a", stream, "replayed 1", "replayed 2", "live")
	r.waitEvent("caught up", EventSourceCaughtUp, 1)
	if got, want := replayFlags(r, "a"), []bool{true, true, false}; !slices.Equal(got, want) {
		t.Fatalf("flags %v, want %v", got, want)
	}
	if entry := r.rec.table[r.rec.allLines()[0].N]; !entry.Replay {
		t.Fatalf("the source's entry does not say replay: %+v", entry)
	}
	// The event comes after the last line of the replay and before the first live line.
	r.rec.mu.Lock()
	defer r.rec.mu.Unlock()
	replayAt, eventAt, liveAt := -1, -1, -1
	for i, f := range r.rec.frames {
		if f.Batch != nil {
			for _, l := range f.Batch.Lines {
				switch string(l.Content) {
				case "replayed 2":
					replayAt = i
				case "live":
					liveAt = i
				}
			}
		}
		if f.Event != nil && f.Event.Type == EventSourceCaughtUp {
			eventAt = i
		}
	}
	if !(replayAt >= 0 && replayAt < eventAt && eventAt < liveAt) {
		t.Fatalf("replay in frame %d, caught up in frame %d, live line in frame %d", replayAt, eventAt, liveAt)
	}
}

func TestASourceWithNothingToReplayIsCaughtUpWhenItOpens(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)}, withReplayCount())
	r.kind.count = func(OpenRequest) (int64, error) { return 0, nil }
	r.start(withReplayMarkers())
	r.waitEvent("caught up", EventSourceCaughtUp, 1)
	stream := r.waitStreams("a", 1)
	r.deliver("a", stream, "live")
	if got := replayFlags(r, "a"); !slices.Equal(got, []bool{false}) {
		t.Fatalf("flags %v", got)
	}
}

func TestNoReplayMarkersWithoutAskingOrWithoutACount(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)}, withReplayCount())
	r.kind.count = func(OpenRequest) (int64, error) { return 1, nil }
	if s := r.start(); s.ReplayMarkers {
		t.Fatal("replay markers were accepted without being asked for")
	}
	r.waitState("a", StateStreaming)
	stream := r.waitStreams("a", 1)
	r.deliver("a", stream, "one")
	if r.kind.replayCalled("a") != 0 || caughtUpEvents(r, "a") != 0 || replayFlags(r, "a")[0] {
		t.Fatal("a session that did not ask got replay markers")
	}

	// A plugin whose kinds count nothing cannot accept.
	r2 := newRig(t, []LogSource{src("a", 1)})
	if s := r2.start(withReplayMarkers()); s.ReplayMarkers {
		t.Fatal("replay markers were accepted by a plugin that counts no replay")
	}
}

func TestASourceThatCannotSayHowMuchItReplaysSendsNoMarkers(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)}, withReplayCount()) // the default count says ErrReplayUnknown
	r.start(withReplayMarkers())
	r.waitState("a", StateStreaming)
	stream := r.waitStreams("a", 1)
	r.deliver("a", stream, "one", "two")
	if got := replayFlags(r, "a"); !slices.Equal(got, []bool{false, false}) {
		t.Fatalf("flags %v", got)
	}
	if entry := r.rec.table[r.rec.allLines()[0].N]; entry.Replay {
		t.Fatalf("the entry says replay: %+v", entry)
	}
	if caughtUpEvents(r, "a") != 0 {
		t.Fatal("a caught-up event for a source whose replay is unknown")
	}
}

func TestACountThatFailsFailsTheAttemptLikeAnOpen(t *testing.T) {
	for name, count := range map[string]func(OpenRequest) (int64, error){
		"an error": func(OpenRequest) (int64, error) { return 0, errors.New("down") },
		"negative": func(OpenRequest) (int64, error) { return -1, nil },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, []LogSource{src("a", 1)}, withReplayCount())
			r.kind.count = count
			r.start(withReplayMarkers())
			r.waitState("a", StateReconnecting)
			if len(r.kind.opened("a")) != 0 {
				t.Fatal("a source was opened after its count failed")
			}
		})
	}
}

func TestAResumedOpeningSkipsTheCountAndSendsNoMarkers(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)}, withReplayCount())
	r.kind.count = func(OpenRequest) (int64, error) { return 1, nil }
	r.start(withReplayMarkers())
	r.waitState("a", StateStreaming)
	first := r.waitStreams("a", 1)
	r.deliver("a", first, lineAt(1, 0, "replayed"), lineAt(2, 0, "live"))
	r.waitEvent("caught up", EventSourceCaughtUp, 1)
	second := r.breakAndReconnect("a", first, 2)
	r.deliver("a", second, lineAt(2, 0, "live"), lineAt(3, 0, "after"))
	if r.kind.replayCalled("a") != 1 || caughtUpEvents(r, "a") != 1 {
		t.Fatalf("the count was asked %d times and %d caught-up events came", r.kind.replayCalled("a"), caughtUpEvents(r, "a"))
	}
	if got := replayFlags(r, "a"); !slices.Equal(got, []bool{true, false, false}) {
		t.Fatalf("flags %v", got)
	}
}

func TestANewInstanceReplaysItsOwnStart(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)}, withReplayCount())
	r.kind.count = func(OpenRequest) (int64, error) { return 1, nil }
	r.start(withReplayMarkers())
	r.waitState("a", StateStreaming)
	first := r.waitStreams("a", 1)
	r.deliver("a", first, "old")
	r.update(src("a", 1, withInstance("i-v2")))
	first.End(nil)
	second := r.waitStreams("a", 2)
	r.deliver("a", second, "new replay", "new live")
	r.waitEvent("caught up twice", EventSourceCaughtUp, 2)
	if r.kind.replayCalled("a") != 2 {
		t.Fatalf("the count was asked %d times", r.kind.replayCalled("a"))
	}
}

func TestAStreamThatEndsBeforeItsReplayIsCountedIsCaughtUpAtItsEnd(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)}, withReplayCount())
	r.kind.count = func(OpenRequest) (int64, error) { return 5, nil }
	r.start(withReplayMarkers())
	r.waitState("a", StateStreaming)
	stream := r.waitStreams("a", 1)
	r.deliver("a", stream, "one", "two")
	stream.End(nil)
	r.waitEvent("caught up", EventSourceCaughtUp, 1)
}

func TestASessionThatDoesNotFollowFlagsEveryLineAsReplayAndIsCaughtUpAtTheEnd(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)}, withReplayCount())
	r.kind.count = func(OpenRequest) (int64, error) { return 0, errors.New("must not be asked") }
	r.start(withReplayMarkers(), withFollow(false))
	r.waitState("a", StateStreaming)
	stream := r.waitStreams("a", 1)
	r.deliver("a", stream, "one", "two")
	stream.End(nil)
	r.waitEvent("caught up", EventSourceCaughtUp, 1)
	if got := replayFlags(r, "a"); !slices.Equal(got, []bool{true, true}) {
		t.Fatalf("flags %v", got)
	}
	if r.kind.replayCalled("a") != 0 {
		t.Fatal("a finite stream was counted")
	}
}

// A source that is stopped while its replay is still coming has no more of it to deliver: it
// is caught up when it stops, and not again when it resumes.
func TestASourceStoppedInTheMiddleOfItsReplayIsCaughtUpWhenItStops(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2)}, withReplayCount())
	r.kind.count = func(OpenRequest) (int64, error) { return 5, nil }
	r.start(withLimit(2), withReplayMarkers())
	r.waitState("b", StateStreaming)
	b := r.waitStreams("b", 1)
	r.deliver("b", b, lineAt(1, 0, "r1"), lineAt(2, 0, "r2"))
	r.updateSelection(DefaultSelection(), 1) // b is the lowest-ordered: it is stopped in its replay
	r.waitClosed(b)
	r.updateSelection(DefaultSelection(), 2) // it gets a slot again and resumes, with no replay
	b2 := r.waitStreams("b", 2)
	r.deliver("b", b2, lineAt(3, 0, "live"))
	if got := caughtUpEvents(r, "b"); got != 1 {
		t.Fatalf("%d caught-up events for b; lines %q, replay flags %v", got, r.rec.texts("b"), replayFlags(r, "b"))
	}
	if got, want := replayFlags(r, "b"), []bool{true, true, false}; !slices.Equal(got, want) {
		t.Fatalf("flags %v, want %v", got, want)
	}
}

// A source that starts after the session did describes its n as replay when its lines are, and
// so does a new instance of a source: the entry travels with the first line of the n, which may
// be a marker the SDK wrote.
func TestTheEntryOfASourceThatStartsAfterTheSessionSaysReplayWhenItsLinesAre(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2)}, withReplayCount())
	r.kind.count = func(OpenRequest) (int64, error) { return 1, nil }
	r.start(withLimit(1), withReplayMarkers())
	r.waitState("a", StateStreaming)
	r.kind.stream("a", 0).End(nil)
	r.waitState("b", StateStreaming)
	b := r.waitStreams("b", 1)
	r.deliver("b", b, "old line", "live line")
	r.waitEvent("b caught up", EventSourceCaughtUp, 1)
	n, flagged := firstLineOf(r, "b", "old line")
	if !flagged || !r.rec.entry(n).Replay {
		t.Fatalf("the line is replay: %v; its entry says %+v", flagged, r.rec.entry(n))
	}
}

func TestTheEntryOfARestartedInstanceSaysReplayWhenItsLinesAre(t *testing.T) {
	r := newRig(t, []LogSource{src("s", 1)}, withReplayCount())
	r.kind.count = func(OpenRequest) (int64, error) { return 1, nil }
	r.start(withReplayMarkers())
	r.waitState("s", StateStreaming)
	first := r.waitStreams("s", 1)
	r.deliver("s", first, "old replay", "old live")
	r.send(SourceEvent{Type: SourceUpdated, Source: src("s", 1, withInstance("i-v2")), Reason: "OOMKilled"})
	first.End(nil)
	second := r.waitStreams("s", 2)
	r.deliver("s", second, "new replay", "new live")
	r.waitEvent("two caught-ups", EventSourceCaughtUp, 2)
	n, flagged := firstLineOf(r, "s", "new replay")
	if !flagged || !r.rec.entry(n).Replay {
		t.Fatalf("the line is replay: %v; its entry says %+v; lines %q", flagged, r.rec.entry(n), r.rec.texts("s"))
	}
}

// firstLineOf finds a line of a source by its text, and says whether it carries the replay flag.
func firstLineOf(r *rig, id, text string) (n uint32, replay bool) {
	for _, l := range r.rec.allLines() {
		if l.Ref.ID == id && l.Text == text {
			return l.N, l.Replay
		}
	}
	r.t.Fatalf("no line %q of %s: %q", text, id, r.rec.texts(id))
	return 0, false
}
