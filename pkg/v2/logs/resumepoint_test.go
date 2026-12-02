package logsv2

import (
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

// A resume point belongs to one instance of a source. A new instance has none until it has
// delivered a line of its own: the point of the instance it replaced is of no use to it. A stream
// of the new instance that breaks before it delivered a line opens from its start again, as a
// restart does, and says nothing of a resume or of lines that were lost. The restart line of the
// instance was written once, when its first opening ended.

func TestAnInstanceThatDeliveredNoLineOpensFromItsStartAgainWhenItsStreamBreaks(t *testing.T) {
	r, first := streamingOldInstance(t)
	second := r.restartSource("s", first)
	r.advance(5 * time.Second) // the new container prints nothing, and its stream breaks
	second.End(errors.New("connection reset"))
	r.waitState("s", StateReconnecting)
	third := r.waitReconnect("s", 3)
	r.waitState("s", StateStreaming)
	fourth := r.breakAndReconnect("s", third, 4) // and once more, with nothing delivered

	for i, req := range r.kind.opened("s")[2:] {
		if req.Source.Instance != "i-v2" || req.Resume != nil || req.TailLines != 0 {
			t.Fatalf("opening %d of the instance %+v: an instance that delivered no line opens from its start", i+3, req)
		}
	}
	r.deliver("s", fourth, lineAt(7, 0, "new"), lineAt(8, 0, "newer"))
	want := []string{"old", "restarted: OOMKilled, exit code 137", "new", "newer"}
	if got := r.rec.texts("s"); !slices.Equal(got, want) {
		t.Fatalf("lines %q, want %q: the restart line once, and no resumed or gap line", got, want)
	}
}

func TestAnInstanceThatWasTurnedOffBeforeItsFirstLineOpensFromItsStartWhenItIsTurnedOnAgain(t *testing.T) {
	r, first := streamingOldInstance(t)
	second := r.restartSource("s", first)
	r.updateSelection(SourceSelection{Rules: []SourceRule{{Text: "nothing is called this"}}}, 0)
	r.waitClosed(second)
	r.updateSelection(DefaultSelection(), 0)
	r.waitOpens("s", 3)
	if req := r.kind.opened("s")[2]; req.Source.Instance != "i-v2" || req.Resume != nil || req.TailLines != 0 {
		t.Fatalf("third opening %+v: an instance that delivered no line opens from its start", req)
	}
	third := r.waitStreams("s", 3)
	r.deliver("s", third, lineAt(7, 0, "new"))
	want := []string{"old", "restarted: OOMKilled, exit code 137", "new"}
	if got := r.rec.texts("s"); !slices.Equal(got, want) {
		t.Fatalf("lines %q, want %q", got, want)
	}
}

// The point of an instance is taken from its own lines, those of the instance it replaced count for
// nothing: the new instance may have lines that are older than the last line of the old one.
func TestTheResumePointOfANewInstanceIsTakenFromItsOwnLines(t *testing.T) {
	r := newRig(t, []LogSource{src("s", 1)})
	r.start()
	r.waitState("s", StateStreaming)
	first := r.waitStreams("s", 1)
	r.deliver("s", first, lineAt(9, 0, "old-1"), lineAt(9, 0, "old-2"))
	second := r.restartSource("s", first)
	r.deliver("s", second, lineAt(3, 0, "new-1"), lineAt(4, 0, "new-2"))
	third := r.breakAndReconnect("s", second, 3)

	req := r.kind.opened("s")[2]
	if req.Resume == nil || !req.Resume.After.Equal(time.UnixMicro(micros(4, 0))) || req.Resume.SkipAt != 1 {
		t.Fatalf("resume %+v, want after 4 s skipping 1: the point of the last line of the new instance", req.Resume)
	}
	r.deliver("s", third, lineAt(4, 0, "new-2"), lineAt(5, 0, "new-3"))
	want := []string{"old-1", "old-2", "restarted: OOMKilled, exit code 137", "new-1", "new-2", "resumed", "new-3"}
	if got := r.rec.texts("s"); !slices.Equal(got, want) {
		t.Fatalf("lines %q, want %q", got, want)
	}
}

// What must not change: the first instance of a source has no earlier instance to open from the
// start of; one that delivered nothing opens with its tail again.
func TestTheFirstInstanceOfASourceThatDeliveredNoLineOpensWithItsTailAgain(t *testing.T) {
	r := newRig(t, []LogSource{src("a", 1)})
	r.start(withTail(100))
	r.waitState("a", StateStreaming)
	first := r.waitStreams("a", 1)
	r.breakAndReconnect("a", first, 2)
	if req := r.kind.opened("a")[1]; req.Resume != nil || req.TailLines != 100 {
		t.Fatalf("second opening %+v: a source that delivered nothing opens with its tail", req)
	}
}

// An instance whose first openings failed to open has not opened: it says it restarted once, when it does.
func TestAnInstanceWhoseFirstOpeningsFailedToOpenSaysItRestartedOnceWhenItOpens(t *testing.T) {
	r := newRig(t, []LogSource{src("s", 1)})
	r.kind.onOpen = func(_ *types.PluginContext, _ OpenRequest, attempt int) (io.ReadCloser, error) {
		if attempt == 1 || attempt == 2 { // the first two openings of the new instance
			return nil, errors.New("container is waiting to start")
		}
		return nil, nil
	}
	r.start()
	r.waitState("s", StateStreaming)
	first := r.waitStreams("s", 1)
	r.deliver("s", first, lineAt(1, 0, "old"))
	r.send(SourceEvent{Type: SourceUpdated, Source: src("s", 1, withInstance("i-v2")), Reason: "OOMKilled, exit code 137"})
	first.End(nil)
	for opening := 2; opening <= 3; opening++ {
		r.waitOpens("s", opening)
		r.pollUntil("s to wait for its next try", func() bool { return r.state("s") == StateReconnecting })
		r.advance(r.waitRetry("s"))
	}
	second := r.waitStreams("s", 2)
	r.deliver("s", second, lineAt(5, 0, "new"))
	want := []string{"old", "restarted: OOMKilled, exit code 137", "new"}
	if got := r.rec.texts("s"); !slices.Equal(got, want) {
		t.Fatalf("lines %q, want %q", got, want)
	}
}
