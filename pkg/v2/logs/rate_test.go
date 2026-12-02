package logsv2

import (
	"fmt"
	"testing"
	"time"
)

// Rule 8.

func manySources(n int) []LogSource {
	out := make([]LogSource, n)
	for i := range out {
		out[i] = src(fmt.Sprintf("s%02d", i+1), int64(i+1))
	}
	return out
}

func (r *rig) totalOpens() int { return len(r.kind.openOrder()) }

func (r *rig) waitTotalOpens(n int) {
	r.t.Helper()
	r.sig.await(r.t, fmt.Sprintf("%d openings", n), func() bool { return r.totalOpens() >= n })
}

func TestASessionOpensTenSourcesAtOnceAndThenOneEveryHundredMilliseconds(t *testing.T) {
	r := newRig(t, manySources(12))
	r.start(withLimit(12))
	r.waitTotalOpens(StartBurst)
	r.sync()
	if got := r.totalOpens(); got != StartBurst {
		t.Fatalf("%d sources opened at once, want %d", got, StartBurst)
	}
	// The ones that wait for a start hold their slot and are connecting.
	if got := r.state("s11"); got != StateConnecting {
		t.Fatalf("s11 is %v, want connecting", got)
	}
	r.advance(StartInterval - time.Millisecond)
	if got := r.totalOpens(); got != StartBurst {
		t.Fatalf("a source opened %d ms early", 1)
	}
	r.advance(time.Millisecond)
	r.waitTotalOpens(StartBurst + 1)
	r.advance(StartInterval - time.Millisecond)
	if got := r.totalOpens(); got != StartBurst+1 {
		t.Fatalf("%d openings after 199 ms, want %d", got, StartBurst+1)
	}
	r.advance(time.Millisecond)
	r.waitTotalOpens(StartBurst + 2)
	if got, want := r.kind.openOrder()[StartBurst:], []string{"s11", "s12"}; got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("late openings %v, want %v", got, want)
	}
}

func TestTheSourceThatStreamsFirstStartsFirstWhenStartsAreScarce(t *testing.T) {
	r := newRig(t, manySources(12))
	r.start(withLimit(12))
	r.waitTotalOpens(StartBurst)
	r.updateSelection(defaultPlus("s12"), 0) // a pin jumps the line, and takes no slot from anyone
	r.advance(StartInterval)
	r.waitTotalOpens(StartBurst + 1)
	if got := r.kind.openOrder()[StartBurst]; got != "s12" {
		t.Fatalf("the next start went to %s, want the pin s12", got)
	}
}

func TestASourceThatLosesItsSlotBeforeItsStartIsNeverOpened(t *testing.T) {
	r := newRig(t, manySources(11))
	r.start(withLimit(11))
	r.waitTotalOpens(StartBurst)
	r.updateSelection(DefaultSelection(), StartBurst) // s11 is the lowest-ordered: it gives its slot up
	r.advance(time.Second)
	if got := r.totalOpens(); got != StartBurst {
		t.Fatalf("%d openings, want %d", got, StartBurst)
	}
	if got := r.state("s11"); got != StateWaiting {
		t.Fatalf("s11 is %v, want waiting", got)
	}
}
