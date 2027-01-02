package logs

import (
	"context"
	"io"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

func TestASourceThatIsNotReadyIsPendingTakesNoSlotAndCountsNoFailure(t *testing.T) {
	r := newRig(t, func(c *engineConfig) { c.Limit = 1 })
	a := r.addWanted("a", 1)
	r.addWanted("b", 2)
	require.Equal(t, []string{"a"}, r.startedIDs())
	r.end(a, ErrSourceNotReady)
	require.Equal(t, signals.StatePending, r.stateOf(a))
	require.Equal(t, []string{"b"}, r.startedIDs(), "its slot goes to the next source")
	require.Zero(t, r.e.br.run, "and no failure is counted")
	require.Equal(t, 1, r.e.counts[signals.StatePending])
	r.e.want(SourceWant{Ref: a, Selected: false, Pinned: false})
	require.Equal(t, signals.StateAvailable, r.stateOf(a), "a source that is not selected is available whatever it was")
	r.e.want(SourceWant{Ref: a, Selected: true, Pinned: false})
	require.Equal(t, signals.StatePending, r.stateOf(a), "and pending again when it is selected")
}

func TestASourceAddedPendingTakesNoSlot(t *testing.T) {
	r := newRig(t)
	r.next++
	ref := r.next
	r.ids[ref] = "a"
	require.NoError(t, r.e.add(Source{
		Ref: ref, ID: "a", Pending: true, Intro: Introduction{Source: ref, ID: "a", Subject: 1},
		Open: func(context.Context, StreamRequest) (io.ReadCloser, error) { return nil, io.EOF },
	}))
	r.e.want(SourceWant{Ref: ref, Selected: true, Pinned: false})
	require.Empty(t, r.startedIDs())
	require.Equal(t, signals.StatePending, r.stateOf(ref))
}

func TestTheFailureClassIsTheBreakersOrThatOfTheLatestFailedSource(t *testing.T) {
	r := newRig(t, func(c *engineConfig) { c.Limit = 1 })
	require.Empty(t, r.e.failureClass())
	a := r.addWanted("a", 1)
	refs := map[string]SourceRef{"b": r.addWanted("b", 2), "c": r.addWanted("c", 3)}
	r.addWanted("d", 4)
	require.Equal(t, []string{"a"}, r.startedIDs())
	r.failNow(a, signals.Invalid(nil))
	require.Equal(t, string(signals.FailInvalid), r.e.failureClass(), "one failure is the latest failure")
	for _, id := range []string{"b", "c"} {
		require.Equal(t, []string{id}, r.startedIDs())
		r.failNow(refs[id], signals.NotFound(nil))
	}
	require.Equal(t, string(signals.FailNotFound), r.e.failureClass(), "three in a row of one class hold the breaker")
}

func TestTheStartIsSettledWhenEverySourceThatHadASlotHasOpenedOrFailed(t *testing.T) {
	r := newRig(t, func(c *engineConfig) { c.Limit = 2 })
	a := r.addWanted("a", 1)
	b := r.addWanted("b", 2)
	r.addWanted("c", 3)
	require.False(t, r.e.readyNow(), "the start has not been marked")
	r.e.markStart()
	require.ElementsMatch(t, []string{"a", "b"}, r.startedIDs())
	require.False(t, r.e.readyNow())
	r.open(a)
	require.False(t, r.e.readyNow(), "b is still connecting")
	r.failNow(b, signals.NotFound(nil))
	require.True(t, r.e.readyNow())
}
