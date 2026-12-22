package logsv2

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// The lifecycle lines at the start of an opening (restarted, resumed and a gap) are written ahead of
// the first line the opening delivers, and carry its timestamp. The lines of an opening are older
// than the moment the SDK noticed the opening: a line stamped with the time it was written would sit
// after the lines that follow it in a viewer that places lines by their timestamp, and the time
// column would run backwards. A line that has no timestamp, and a line that an opening writes when it
// ends before it delivered a line, carry the time they were written.

// waitOpened waits until the scheduler holds the stream of an instance of a source as open.
func (r *rig) waitOpened(id, instance string) {
	r.t.Helper()
	r.pollUntil(fmt.Sprintf("%s to be open on %s", id, instance), func() bool {
		var got string
		if err := r.call(r.sched(), func() { got = r.sched().catalog[SourceRef{ID: id}].openedInstance }); err != nil {
			r.t.Fatalf("waitOpened: %v", err)
		}
		return got == instance
	})
}

// waitDelivered waits until the scheduler has written n lines that the streams of the instance a
// source opened last delivered, and whatever it wrote ahead of them. A new instance starts at none.
func (r *rig) waitDelivered(id string, n int64) {
	r.t.Helper()
	r.pollUntil(fmt.Sprintf("%d lines of %s to be written", n, id), func() bool {
		var got int64
		if err := r.call(r.sched(), func() { got = r.sched().catalog[SourceRef{ID: id}].delivered }); err != nil {
			r.t.Fatalf("waitDelivered: %v", err)
		}
		return got >= n
	})
}

// restartSource has the plugin report a new instance of a source with a reason and ends the stream of
// the instance that was open, as a container that exits does. It returns the stream of the new
// instance once the scheduler holds it as open.
func (r *rig) restartSource(id string, old *fakeStream) *fakeStream {
	r.t.Helper()
	r.send(SourceEvent{Type: SourceUpdated, Source: src(id, 1, withInstance("i-v2")), Reason: "OOMKilled, exit code 137"})
	old.End(nil)
	next := r.waitStreams(id, 2)
	r.waitOpened(id, "i-v2")
	return next
}

// streamingOldInstance opens the only source, "s", and has its first instance deliver a line.
func streamingOldInstance(t *testing.T, opts ...rigOption) (*rig, *fakeStream) {
	t.Helper()
	r := newRig(t, []LogSource{src("s", 1)}, opts...)
	r.start()
	r.waitState("s", StateStreaming)
	first := r.waitStreams("s", 1)
	r.deliver("s", first, lineAt(1, 0, "old"))
	return r, first
}

func TestTheRestartLineCarriesTheTimestampOfTheFirstLineOfTheNewInstance(t *testing.T) {
	r, first := streamingOldInstance(t)
	r.advance(time.Hour) // the plugin notices the new instance long after the container printed its lines
	second := r.restartSource("s", first)
	r.deliver("s", second, lineAt(5, 0, "new"), lineAt(6, 0, "newer"))

	if got, want := r.rec.texts("s"), []string{"old", "restarted: OOMKilled, exit code 137", "new", "newer"}; !slices.Equal(got, want) {
		t.Fatalf("lines %q, want %q", got, want)
	}
	lines := r.rec.allLines()
	marker := lines[1]
	if marker.Origin != LogLineOriginSystem || marker.Level != LogLevelWarn || marker.N != lines[2].N || marker.N == lines[0].N {
		t.Errorf("marker %+v: a system line of the new instance, n %d", marker, lines[2].N)
	}
	if marker.TS != micros(5, 0) {
		t.Errorf("the restart line is stamped %d, want %d, the timestamp of the line it goes ahead of", marker.TS, micros(5, 0))
	}
	for i := 1; i < len(lines); i++ {
		if lines[i].TS < lines[i-1].TS {
			t.Errorf("line %d, %q, is stamped %d, before the %d of the line ahead of it", i, lines[i].Text, lines[i].TS, lines[i-1].TS)
		}
	}
}

func TestTheRestartLineAheadOfALineWithoutATimestampCarriesTheTimeItWasWritten(t *testing.T) {
	r, first := streamingOldInstance(t)
	second := r.restartSource("s", first)
	r.advance(7 * time.Second) // the stream has been open for a while when its first line comes
	wroteAt := r.clock.Now().UnixMicro()
	second.Feed("a line with no timestamp")
	r.waitDelivered("s", 1) // before the clock moves again
	r.flushUntil("s", 3)

	if got, want := r.rec.texts("s"), []string{"old", "restarted: OOMKilled, exit code 137", "a line with no timestamp"}; !slices.Equal(got, want) {
		t.Fatalf("lines %q, want %q", got, want)
	}
	if got := r.rec.allLines()[1].TS; got != wroteAt {
		t.Errorf("the restart line is stamped %d, want %d, the time it was written, ahead of the line", got, wroteAt)
	}
}

// An opening that delivers no line writes the restart line when it ends or fails, and writes it once.
func TestAnOpeningThatEndsBeforeItsFirstLineStillWritesItsRestartLineOnce(t *testing.T) {
	cases := []struct {
		name  string
		end   error
		state SourceState
	}{
		{"the stream breaks", errors.New("connection reset"), StateReconnecting},
		{"the stream ends", nil, StateEnded},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, first := streamingOldInstance(t)
			second := r.restartSource("s", first)
			r.advance(5 * time.Second) // the new container prints nothing, and then its stream ends
			second.End(c.end)
			r.waitState("s", c.state)
			endedAt := r.clock.Now().UnixMicro()
			r.flushUntil("s", 2)

			if got, want := r.rec.texts("s"), []string{"old", "restarted: OOMKilled, exit code 137"}; !slices.Equal(got, want) {
				t.Fatalf("lines %q, want %q", got, want)
			}
			lines := r.rec.allLines()
			if lines[1].Origin != LogLineOriginSystem || lines[1].N == lines[0].N {
				t.Errorf("marker %+v: a system line of the new instance", lines[1])
			}
			if lines[1].TS != endedAt {
				t.Errorf("the restart line is stamped %d, want %d, the time its opening ended", lines[1].TS, endedAt)
			}
			if c.end == nil {
				return
			}
			// The reconnect that follows has no restart to say, whatever it delivers.
			third := r.waitReconnect("s", 3)
			r.deliver("s", third, lineAt(7, 0, "later"))
			restarts := 0
			for _, text := range r.rec.texts("s") {
				if strings.HasPrefix(text, "restarted") {
					restarts++
				}
			}
			if restarts != 1 {
				t.Fatalf("%d restart lines in %q, want 1", restarts, r.rec.texts("s"))
			}
		})
	}
}

// waitReconnect lets the backoff of a source that already reconnects pass, and returns the
// stream of its next opening.
func (r *rig) waitReconnect(id string, opening int) *fakeStream {
	r.t.Helper()
	r.advance(r.waitRetry(id))
	return r.waitStreams(id, opening)
}

// An opening that ends for good before its first line says that it restarted, and then says how it
// ended.
func TestAnOpeningThatEndsForGoodBeforeItsFirstLineSaysItRestartedFirst(t *testing.T) {
	cases := []struct {
		name  string
		end   error
		state SourceState
		want  string
	}{
		{"the source ends with a reason", EndedError{Reason: "the container was deleted"}, StateEnded, "ended: the container was deleted"},
		{"the stream fails for good", resourcev2.NewError("NOT_FOUND", "Gone."), StateFailed, "failed: NOT_FOUND: Gone."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, first := streamingOldInstance(t)
			second := r.restartSource("s", first)
			second.End(c.end)
			r.waitState("s", c.state)
			r.flushUntil("s", 3)
			if got, want := r.rec.texts("s"), []string{"old", "restarted: OOMKilled, exit code 137", c.want}; !slices.Equal(got, want) {
				t.Fatalf("lines %q, want %q", got, want)
			}
			lines := r.rec.allLines()
			if lines[1].N != lines[2].N {
				t.Errorf("the restart line has n %d and the line that says how it ended n %d", lines[1].N, lines[2].N)
			}
		})
	}
}

// A source that is taken away, or turned off, before the new instance has delivered a line still
// says that it restarted, and says it first.
func TestASourceThatIsRemovedBeforeTheFirstLineOfItsNewInstanceSaysItRestartedFirst(t *testing.T) {
	r, first := streamingOldInstance(t)
	r.restartSource("s", first)
	r.remove("s")
	r.flushUntil("s", 3)
	if got, want := r.rec.texts("s"), []string{"old", "restarted: OOMKilled, exit code 137", "removed"}; !slices.Equal(got, want) {
		t.Fatalf("lines %q, want %q", got, want)
	}
	lines := r.rec.allLines()
	if lines[1].N != lines[2].N {
		t.Errorf("the restart line has n %d and the removal n %d", lines[1].N, lines[2].N)
	}
}

func TestASourceThatIsTurnedOffBeforeTheFirstLineOfItsNewInstanceStillSaysItRestarted(t *testing.T) {
	r, first := streamingOldInstance(t)
	second := r.restartSource("s", first)
	r.updateSelection(SourceSelection{Rules: []SourceRule{{Text: "nothing is called this"}}}, 0)
	r.waitClosed(second)
	r.flushUntil("s", 2)
	if got, want := r.rec.texts("s"), []string{"old", "restarted: OOMKilled, exit code 137"}; !slices.Equal(got, want) {
		t.Fatalf("lines %q, want %q", got, want)
	}
}

// The entry of the n is made from the first line of the n, which is the restart line when the
// opening ends before it delivers one: it is made under the replay table of the opening.
func TestTheEntryOfARestartedInstanceSaysReplayWhenItsOpeningEndsBeforeALine(t *testing.T) {
	r := newRig(t, []LogSource{src("s", 1)}, withReplayCount())
	r.kind.count = func(OpenRequest) (int64, error) { return 1, nil }
	r.start(withReplayMarkers())
	r.waitState("s", StateStreaming)
	first := r.waitStreams("s", 1)
	r.deliver("s", first, "old replay")
	second := r.restartSource("s", first)
	second.End(nil)
	r.waitState("s", StateEnded)
	r.flushUntil("s", 2)
	marker := r.rec.allLines()[1]
	if marker.Origin != LogLineOriginSystem || !strings.HasPrefix(marker.Text, "restarted") || !r.rec.entry(marker.N).Replay {
		t.Fatalf("marker %+v; its entry says %+v", marker, r.rec.entry(marker.N))
	}
}

// Resumed, then a gap, then the line, all with the timestamp of the line.
func TestTheResumedAndTheGapLineCarryTheTimestampOfTheLineTheyGoAheadOf(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.start()
	r.waitState("a", StateStreaming)
	first := r.waitStreams("a", 1)
	r.deliver("a", first, lineAt(2, 0, "two"))
	second := r.breakAndReconnect("a", first, 2)
	// The stream starts after the point it was asked for: the lines in between were lost.
	r.deliver("a", second, lineAt(2, 1, "later"), lineAt(3, 0, "three"))

	lines := r.rec.allLines()
	if len(lines) != 5 || lines[1].Text != "resumed" || !strings.Contains(lines[2].Text, "missing") || lines[3].Text != "later" {
		t.Fatalf("lines %q: want resumed, then the gap, then the line they go ahead of", r.rec.texts("a"))
	}
	for _, i := range []int{1, 2} {
		if lines[i].Origin != LogLineOriginSystem || lines[i].TS != micros(2, 1000) || lines[i].N != lines[3].N {
			t.Errorf("line %d is %+v, want a system line of the source stamped %d, that of %q", i, lines[i], micros(2, 1000), lines[3].Text)
		}
	}
	if lines[1].Level != LogLevelInfo || lines[2].Level != LogLevelWarn {
		t.Errorf("levels %v and %v", lines[1].Level, lines[2].Level)
	}
}

func TestTheGapLineOfATailOpeningCarriesTheTimestampOfTheFirstLineOfTheTail(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.start(withTail(100))
	r.waitState("a", StateStreaming)
	first := r.waitStreams("a", 1)
	r.deliver("a", first, lineAt(5, 0, "five"))
	second := r.breakAndReconnect("a", first, 2)
	old := make([]string, ResumeMaxLines+1)
	for i := range old {
		old[i] = lineAt(1, i, "old")
	}
	second.Feed(old...) // the resume cannot reach its point: the source opens with its tail
	r.waitOpens("a", 3)
	third := r.waitStreams("a", 3)
	r.deliver("a", third, lineAt(9, 0, "tail-1"), lineAt(9, 1, "tail-2"))

	lines := r.rec.allLines()
	if len(lines) != 4 || !strings.Contains(lines[1].Text, "missing") || lines[2].Text != "tail-1" {
		t.Fatalf("lines %q", r.rec.texts("a"))
	}
	if lines[1].Origin != LogLineOriginSystem || lines[1].TS != micros(9, 0) {
		t.Errorf("the gap line is %+v, want it stamped %d, the timestamp of the line it goes ahead of", lines[1], micros(9, 0))
	}
}
