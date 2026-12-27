package logtest_test

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	logsv2 "github.com/omniviewdev/plugin-sdk/pkg/v2/logs"
	"github.com/omniviewdev/plugin-sdk/pkg/v2/logs/logtest"
)

// A workload of three containers that has room for two: the third waits for a slot, and gets the
// slot of the one that ends.
func TestAWorkloadOfThreeSourcesWithRoomForTwoStartsTheWaitingOneWhenOneEnds(t *testing.T) {
	h := logtest.New(t, logtest.WithSources(logtest.Container("a", 1), logtest.Container("b", 2), logtest.Container("c", 3)))
	h.Kind.Script("a").Write("a one", "a two")
	h.Kind.Script("b").Write("b one")
	h.Start(logtest.WithLimit(2))
	h.WaitState("a", logsv2.StateStreaming)
	h.WaitState("b", logsv2.StateStreaming)

	c := h.Source("c")
	if c.State != logsv2.StateWaiting || c.WaitingReason != logsv2.WaitingLimit || !c.Selected {
		t.Fatalf("c is %+v, want selected and waiting for the limit", c)
	}
	if n := len(h.Kind.Script("c").Opens()); n != 0 {
		t.Fatalf("c was opened %d times without a slot", n)
	}
	if got := h.Summary().Streaming; got != 2 {
		t.Fatalf("%d sources hold a slot", got)
	}

	// The lines of both sources come in batches whose tables name the source of each line.
	h.FlushLines("a", 2)
	h.FlushLines("b", 1)
	if got := h.Texts("a"); !slices.Equal(got, []string{"a one", "a two"}) {
		t.Fatalf("lines of a %q", got)
	}
	seen := map[string]bool{}
	for _, b := range h.Batches() {
		for _, e := range b.Entries {
			seen[e.Ref.ID] = true
		}
		for _, l := range b.Lines {
			if l.Source.ID == "" || l.Batch == 0 {
				t.Fatalf("a line of a batch was not resolved to its source: %+v", l)
			}
		}
	}
	if !seen["a"] || !seen["b"] || seen["c"] {
		t.Fatalf("batches described %v", seen)
	}

	// a ends and c takes its slot.
	h.WaitStreams("a", 1)
	h.Kind.Script("a").End()
	h.WaitState("a", logsv2.StateEnded)
	h.WaitState("c", logsv2.StateStreaming)
	// a and b open together, in either order; c opens last, once a has ended.
	if got := h.Kind.OpenOrder(); len(got) != 3 || got[2] != "c" || !slices.Contains(got[:2], "a") || !slices.Contains(got[:2], "b") {
		t.Fatalf("openings %v", got)
	}
	if got := h.Source("b").State; got != logsv2.StateStreaming {
		t.Fatalf("b is %s", logtest.StateName(got))
	}
	if sum := h.Summary(); sum.Streaming != 2 || sum.Waiting == nil || *sum.Waiting != 0 {
		t.Fatalf("summary %+v", sum)
	}
}

func TestAnUpdateOfTheSelectionStartsWhatItAddsAndStopsWhatItDrops(t *testing.T) {
	h := logtest.New(t, logtest.WithSources(logtest.Container("a", 1), logtest.Container("b", 2, logtest.NotDefault)))
	first := h.Start()
	h.WaitState("a", logsv2.StateStreaming)
	if got := h.State("b"); got != logsv2.StateAvailable {
		t.Fatalf("b, outside the default rule, is %s", logtest.StateName(got))
	}

	// Pinning b starts it.
	res := h.UpdateSelection(logsv2.SourceSelection{Rules: []logsv2.SourceRule{{DefaultsOnly: true}}, Include: []logsv2.SourceRef{{ID: "b"}}}, 0)
	h.WaitState("b", logsv2.StateStreaming)
	if res.Revision <= first.Summary.Revision {
		t.Fatalf("the revision went from %d to %d", first.Summary.Revision, res.Revision)
	}
	if info := h.Source("b"); !info.Pinned || !info.Selected {
		t.Fatalf("b is %+v", info)
	}

	// A selection that keeps only b stops a, and a new limit is applied.
	res = h.UpdateSelection(logsv2.SourceSelection{Include: []logsv2.SourceRef{{ID: "b"}}}, 5)
	h.WaitClosed("a")
	if res.Limit != 5 || h.Summary().Limit != 5 {
		t.Fatalf("limit %d, summary %+v", res.Limit, h.Summary())
	}
	if got := h.State("a"); got != logsv2.StateAvailable {
		t.Fatalf("a is %s", logtest.StateName(got))
	}
	if h.Kind.Script("b").Closed() {
		t.Fatal("b was stopped by an update that keeps it")
	}
}

func TestASourceThatEndsWithAReasonIsEndedWithItsMessage(t *testing.T) {
	h := logtest.New(t, logtest.WithSources(logtest.Container("a", 1), logtest.Container("b", 2)))
	h.Kind.Script("b").EndedOnOpen("No previous instance")
	h.Start(logtest.WithLimit(1))
	h.WaitState("a", logsv2.StateStreaming)
	h.WaitStreams("a", 1)
	h.Kind.Script("a").Write("one")
	h.Kind.Script("a").WriteRaw([]byte("two")) // the last line has no line break
	h.Kind.Script("a").EndWith("the container was deleted")
	h.WaitState("a", logsv2.StateEnded)

	if got := h.FlushLines("a", 3); !slices.Equal(got, []string{"one", "two", "ended: the container was deleted"}) {
		t.Fatalf("lines of a %q", got)
	}
	if info := h.Source("a"); info.EndedMessage != "the container was deleted" || info.FailureCode != "" {
		t.Fatalf("a is %+v", info)
	}
	// b was refused with a reason when it took the slot of a: that is an end as well, not a failure.
	h.WaitState("b", logsv2.StateEnded)
	if info := h.Source("b"); info.EndedMessage != "No previous instance" || info.FailureCode != "" {
		t.Fatalf("b is %+v", info)
	}
	if sum := h.Summary(); sum.Failed == nil || *sum.Failed != 0 {
		t.Fatalf("summary %+v", sum)
	}
}

func TestASourceThatFailsWithAClassFailsForGoodAndOneThatIsNotReadyWaitsForItsInstance(t *testing.T) {
	h := logtest.New(t, logtest.WithSources(
		logtest.Container("gone", 1), logtest.Container("late", 2), logtest.Container("slow", 3),
	))
	h.Kind.Script("gone").Fail("NOT_FOUND", "the pod is gone")
	h.Kind.Script("late").NotReady()
	h.Kind.Script("slow").Block()
	h.Start()

	h.WaitState("gone", logsv2.StateFailed)
	if info := h.Source("gone"); info.FailureCode != "NOT_FOUND" {
		t.Fatalf("gone is %+v", info)
	}
	h.WaitState("late", logsv2.StatePending)

	// slow is being opened, and goes on when it is released.
	h.WaitOpens("slow", 1)
	if got := h.State("slow"); got != logsv2.StateConnecting {
		t.Fatalf("slow is %s", logtest.StateName(got))
	}
	h.Kind.Script("slow").Release()
	h.WaitState("slow", logsv2.StateStreaming)

	// A new instance of the source that was not ready opens it.
	h.Kind.Script("late").Ready()
	h.Update(logtest.Container("late", 2, logtest.WithInstance("i-late-2")))
	h.WaitState("late", logsv2.StateStreaming)
	if n := len(h.Kind.Script("gone").Opens()); n != 1 {
		t.Fatalf("a source that failed for good was opened %d times", n)
	}
}

func TestAResolverThatAddsASourceLaterStartsItAndOneThatRemovesItEndsIt(t *testing.T) {
	h := logtest.New(t, logtest.WithSources(logtest.Container("a", 1)))
	h.Start()
	h.WaitState("a", logsv2.StateStreaming)
	if reqs := h.Resolver.Requests(); len(reqs) != 1 || !reqs[0].Watch || reqs[0].Origin.ResourceKey != logtest.WorkloadResource {
		t.Fatalf("resolver calls %+v", reqs)
	}

	h.Add(logtest.Container("b", 2))
	h.WaitState("b", logsv2.StateStreaming)
	if sum := h.Summary(); sum.Total == nil || *sum.Total != 2 {
		t.Fatalf("summary %+v", sum)
	}

	// A change of the label is an update, and a removal takes the source out.
	renamed := logtest.Container("b", 2)
	renamed.Label = "b renamed"
	h.Update(renamed)
	if got := h.Source("b").Label; got != "b renamed" {
		t.Fatalf("label %q", got)
	}
	h.Remove("a")
	h.WaitState("a", logsv2.StateRemoved)
	h.WaitClosed("a")

	// The session goes on after the resolver closes its events: nothing more is watched.
	h.CloseEvents()
	if got := h.State("b"); got != logsv2.StateStreaming {
		t.Fatalf("b is %s", logtest.StateName(got))
	}
}

func TestTheClockMovesOnlyWhenTheTestMovesIt(t *testing.T) {
	h := logtest.New(t, logtest.WithSources(logtest.Container("a", 1)))
	h.Start()
	h.WaitState("a", logsv2.StateStreaming)
	h.WaitStreams("a", 1)
	h.Kind.Script("a").Write("line")
	// A line waits for its batch for the batch delay of the fake clock, and not a moment less.
	h.Advance(logsv2.BatchDelay - time.Millisecond)
	if got := h.Texts("a"); len(got) != 0 {
		t.Fatalf("the line came before its batch was due: %q", got)
	}
	h.FlushLines("a", 1)
}

// failingTB turns the failure of a wait into a message the test can read.
type failingTB struct {
	testing.TB
	msg    string
	failed bool
}

func (f *failingTB) Fatalf(format string, args ...any) {
	f.msg, f.failed = fmt.Sprintf(format, args...), true
	runtime.Goexit()
}

// failure runs fn on a goroutine of its own, as a test does, and returns the message of the failure
// that ends it.
func failure(t *testing.T, fn func(tb testing.TB)) string {
	t.Helper()
	tb := &failingTB{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn(tb)
	}()
	// The goroutine is over: what it recorded is read with no second channel to race it.
	<-done
	if !tb.failed {
		t.Fatal("the helper did not fail")
	}
	return tb.msg
}

func TestAWaitThatCannotBeSatisfiedFailsWithWhatItAwaitedAndHowTheSessionLooks(t *testing.T) {
	msg := failure(t, func(tb testing.TB) {
		h := logtest.New(tb, logtest.WithTimeout(50*time.Millisecond), logtest.WithSources(logtest.Container("a", 1)))
		h.Start()
		h.WaitLines("a", 3)
	})
	for _, want := range []string{"waiting for 3 lines of a", "50ms", "sources: a=", "openings"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("the failure %q does not say %q", msg, want)
		}
	}
}

func TestAResolverEventForASessionThatDoesNotFollowFailsAtOnce(t *testing.T) {
	msg := failure(t, func(tb testing.TB) {
		h := logtest.New(tb, logtest.WithSources(logtest.Container("a", 1)))
		h.Start(logtest.WithFollow(false))
		h.Add(logtest.Container("b", 2))
	})
	if !strings.Contains(msg, "no session that watches") {
		t.Fatalf("the failure is %q", msg)
	}
}

func TestAHarnessWithoutASessionFailsWithTheCallThatIsMissing(t *testing.T) {
	msg := failure(t, func(tb testing.TB) {
		h := logtest.New(tb)
		h.Summary()
	})
	if !strings.Contains(msg, "call Start first") {
		t.Fatalf("the failure is %q", msg)
	}
}

func TestAnAuthorsOwnResourceAndKindRunUnderTheHarness(t *testing.T) {
	resolver := logtest.NewResolver(t, logsv2.LogSource{ID: "x", Kind: "mine", Label: "x", Instance: "i", Default: true})
	kind := logtest.NewKind()
	kind.Script("x").Write("hello")
	h := logtest.New(t,
		logtest.WithResource("mine", logsv2.LogResource{Resolve: resolver.Resolve}),
		logtest.WithKind("mine", kind.SourceKind()),
	)
	h.Start(logtest.OnResource("mine", "r1"), logtest.WithFollow(false))
	h.FlushLines("x", 1)
	if got := h.Texts("x"); !slices.Equal(got, []string{"hello"}) {
		t.Fatalf("lines %q", got)
	}
	if len(resolver.Requests()) != 1 {
		t.Fatalf("calls of the author's resolver: %d", len(resolver.Requests()))
	}
}
