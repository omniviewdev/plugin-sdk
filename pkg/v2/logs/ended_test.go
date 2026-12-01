package logsv2

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

// A source can have no stream to give and none to come, with a reason that the user is told: the
// previous container of one that never restarted. That is not a failure and not a transient break
// either, so a kind says it with an EndedError: the source is ended, its slot is free, it is not
// tried again and it does not count in the breaker.

// markers lists the system lines of a source.
func (r *rig) markers(id string) []string {
	var out []string
	for _, l := range r.rec.allLines() {
		if l.Ref.ID == id && l.Origin == LogLineOriginSystem {
			out = append(out, l.Text)
		}
	}
	return out
}

func TestASourceThatEndsWithAReasonIsEndedAndNotFailedNorRetried(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2)})
	r.kind.onOpen = failing(EndedError{Reason: "No previous instance"}, "a")
	r.start(withLimit(1))
	r.waitState("a", StateEnded)
	r.waitState("b", StateStreaming) // the slot is free at once

	// The state says why, and no failure is told.
	got, _ := r.rec.stateOf("a")
	if got.EndedMessage != "No previous instance" || got.FailureCode != "" || got.FailureMessage != "" {
		t.Fatalf("the event of a says %+v", got)
	}
	if info := r.info("a"); info.State != StateEnded || info.EndedMessage != "No previous instance" {
		t.Fatalf("a is %+v", info)
	}
	// The line is in the order of the lines of the source.
	r.flushUntil("a", 1)
	if got := r.markers("a"); !slices.Equal(got, []string{"ended: No previous instance"}) {
		t.Fatalf("system lines %q", got)
	}
	// It is not tried again, and it counts for no failure.
	r.advance(time.Hour)
	if n := len(r.kind.opened("a")); n != 1 {
		t.Fatalf("an ended source was opened %d times", n)
	}
	if sum := r.summary(); known(sum.Failed) != 0 || sum.FailureClass != "" || r.snapshot().Status != SessionActive {
		t.Fatalf("summary %s class %q", describeCounts(sum), sum.FailureClass)
	}
}

func TestSourcesThatEndWithAReasonDoNotOpenTheBreaker(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2), src("c", 3), src("d", 4)})
	r.kind.onOpen = failing(EndedError{Reason: "No previous instance"}, "a", "b", "c")
	r.start(withLimit(1))
	r.waitState("d", StateStreaming) // after as many as it takes to open the breaker, the next source still gets its slot
	if sum := r.summary(); sum.FailureClass != "" {
		t.Fatalf("the failure class is %q", sum.FailureClass)
	}
}

func TestAStreamThatEndsWithAReasonDeliversItsLastLinesAndThenEndsTheSource(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.start()
	r.waitState("a", StateStreaming)
	stream := r.waitStreams("a", 1)
	stream.Feed("one")
	stream.FeedRaw([]byte("two")) // the last line, without a line break
	stream.End(fmt.Errorf("previous: %w", EndedError{Reason: "the container was deleted"}))
	r.waitState("a", StateEnded)
	r.flushUntil("a", 3)
	if got, want := r.rec.texts("a"), []string{"one", "two", "ended: the container was deleted"}; !slices.Equal(got, want) {
		t.Fatalf("lines %q, want %q", got, want)
	}
	if info := r.info("a"); info.EndedMessage != "the container was deleted" || info.FailureCode != "" {
		t.Fatalf("a is %+v", info)
	}
	r.advance(time.Hour)
	if n := len(r.kind.opened("a")); n != 1 {
		t.Fatalf("an ended source was opened %d times", n)
	}
}

func TestAnEndedErrorIsKnownAsAValueAsAPointerAndWrapped(t *testing.T) {
	for name, err := range map[string]error{
		"a value":   EndedError{Reason: "gone"},
		"a pointer": &EndedError{Reason: "gone"},
		"wrapped":   fmt.Errorf("opening: %w", &EndedError{Reason: "gone"}),
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, []LogSource{src("a", 1)})
			r.kind.onOpen = failing(err, "a")
			r.start()
			r.waitState("a", StateEnded)
			if info := r.info("a"); info.EndedMessage != "gone" {
				t.Fatalf("a is %+v", info)
			}
		})
	}
}

// The reason is public text of the plugin, bounded like the reason of an event.
func TestTheReasonOfAnEndedSourceIsValidTextOfAtMostTwoHundredAndFiftySixBytes(t *testing.T) {
	for name, c := range map[string]struct{ reason, want string }{
		"bytes that are not UTF-8": {"bad\xffreason", "bad\uFFFDreason"},
		"too long":                 {filled(300), filled(256)},
		"cut where a character ends": {
			"a" + strings.Repeat("é", 200), "a" + strings.Repeat("é", 127),
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, []LogSource{src("a", 1)})
			r.kind.onOpen = failing(EndedError{Reason: c.reason}, "a")
			r.start()
			r.waitState("a", StateEnded)
			if got := r.info("a").EndedMessage; got != c.want {
				t.Fatalf("the message is %q, want %q", got, c.want)
			}
			r.flushUntil("a", 1)
			if got := r.markers("a"); !slices.Equal(got, []string{"ended: " + c.want}) {
				t.Fatalf("system lines %q", got)
			}
		})
	}
}

// An ended source is opened again by a new instance and by nothing else, and what it said when it
// ended goes with the state.
func TestAnEndedSourceStaysEndedForItsInstanceAndOpensAgainForANewOne(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.kind.onOpen = func(_ *types.PluginContext, _ OpenRequest, attempt int) (io.ReadCloser, error) {
		if attempt == 0 {
			return nil, EndedError{Reason: "No previous instance"}
		}
		return nil, nil
	}
	r.start()
	r.waitState("a", StateEnded)

	// A change that is not a new instance leaves it ended.
	renamed := src("a", 1)
	renamed.Label = "a, renamed"
	r.update(renamed)
	r.advance(time.Hour)
	if n := len(r.kind.opened("a")); n != 1 || r.state("a") != StateEnded {
		t.Fatalf("a was opened %d times and is %v after an update that is not a new instance", n, r.state("a"))
	}

	r.update(src("a", 1, withInstance("i-2")))
	r.waitState("a", StateStreaming)
	if n := len(r.kind.opened("a")); n != 2 {
		t.Fatalf("a was opened %d times, want 2", n)
	}
	if got := r.info("a").EndedMessage; got != "" {
		t.Fatalf("a source that streams again says it ended: %q", got)
	}
}

func TestASessionThatDoesNotFollowCompletesWhenASourceHasEndedWithAReason(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1), src("b", 2)})
	r.kind.onOpen = failing(EndedError{Reason: "No previous instance"}, "a")
	r.start(withFollow(false))
	r.waitState("b", StateStreaming)
	r.kind.stream("b", 0).End(nil)
	if ended := r.waitEvent("the end", EventSessionEnded, 1)[0]; ended.Cause != EndCompleted {
		t.Fatalf("end %+v", ended)
	}
}
