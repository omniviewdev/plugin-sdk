package logs

import (
	"context"
	"io"
	"strconv"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// summaries are the summary reports that the sink took, in order.
func (s *recordSink) summaries() []signals.Summary {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []signals.Summary
	for _, ev := range s.events {
		if ev.Kind == signals.SessionSummary {
			out = append(out, ev.Summary)
		}
	}
	return out
}

func (s *recordSink) kinds(kind signals.SessionEventKind) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, ev := range s.events {
		if ev.Kind == kind {
			n++
		}
	}
	return n
}

func addWanted(t *testing.T, r *schedRig, id string, open openFunc) SourceRef {
	t.Helper()
	r.next++
	ref := r.next
	def := &NewSubject{PluginID: "p", Subject: podSubject("pod-" + id)}
	src := subjectSource(ref, id, SubjectRef(ref), def, open)
	src.ReplayCount = nil
	require.NoError(t, r.s.Add(t.Context(), src))
	require.NoError(t, r.s.Want(t.Context(), ref, true, false))
	return ref
}

// The counts of the catalog go in a summary report at most once in SummaryInterval, and the changes that come between
// are one report, with the latest counts.
func TestTheSummaryIsReportedOncePerIntervalWithTheLatestCounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		require.NoError(t, r.s.SetCatalog(t.Context(), CatalogInfo{Total: 3, Revision: 1}))
		synctest.Wait()
		first := r.sink.summaries()
		require.Len(t, first, 1, "the first summary is not held back")
		require.Equal(t, 3, *first[0].Total)
		require.Equal(t, uint64(1), first[0].Revision)

		o := &opener{}
		addWanted(t, r, "a", o.open)
		require.NoError(t, r.s.SetCatalog(t.Context(), CatalogInfo{Total: 4, Revision: 2}))
		require.NoError(t, r.s.SetCatalog(t.Context(), CatalogInfo{Total: 5, Revision: 3, Stopped: true}))
		synctest.Wait()
		require.Len(t, r.sink.summaries(), 1, "the changes inside the interval wait")
		require.Equal(t, 1, r.clock.calls(), "and arm the one deadline that says when")

		r.clock.Advance(SummaryInterval)
		synctest.Wait()
		all := r.sink.summaries()
		require.Len(t, all, 2)
		last := all[1]
		require.Equal(t, 5, *last.Total)
		require.Equal(t, uint64(3), last.Revision)
		require.True(t, last.CatalogStopped)
		require.Equal(t, 1, *last.Selected)
		require.Equal(t, 1, last.Streaming)
		require.Equal(t, 1, r.clock.calls(), "an idle session holds no deadline")
		require.ErrorIs(t, r.stop(), context.Canceled)
	})
}

// An owner of a catalog that does not count what it left out says nothing of it, and one that counts more than a report
// may hold is cut to the cap, which keeps the report one that is sent.
func TestTheSummaryHoldsTheDroppedCountToTheCapOnSources(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		require.NoError(t, r.s.SetCatalog(t.Context(), CatalogInfo{Revision: 1}))
		synctest.Wait()
		require.NoError(t, r.s.SetCatalog(t.Context(),
			CatalogInfo{Revision: 2, Dropped: new(signals.MaxSourceCount + 1)}))
		r.clock.Advance(SummaryInterval)
		synctest.Wait()
		all := r.sink.summaries()
		require.Len(t, all, 2)
		require.Nil(t, all[0].Dropped)
		require.NotNil(t, all[1].Dropped)
		require.Equal(t, signals.MaxSourceCount, *all[1].Dropped)
		require.NoError(t, signals.SessionEvent{Kind: signals.SessionSummary, Summary: all[1]}.Validate())
		require.ErrorIs(t, r.stop(), context.Canceled)
	})
}

func TestTheSessionIsReadyOnceTheSourcesOfItsStartHaveSettled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t, func(c *Config) { c.Limit = 2 })
		b, c := &opener{err: signals.NotFound(nil)}, &opener{}
		hold := make(chan struct{})
		slow := func(context.Context, StreamRequest) (io.ReadCloser, error) {
			<-hold
			return newPipe(), nil
		}
		addWanted(t, r, "a", slow)
		addWanted(t, r, "b", b.open)
		addWanted(t, r, "c", c.open)
		require.NoError(t, r.s.Begin(t.Context()))
		synctest.Wait()
		require.Zero(t, r.sink.kinds(signals.SessionReady), "b has failed, but a has not opened its stream yet")
		close(hold)
		synctest.Wait()
		require.Equal(t, 1, r.sink.kinds(signals.SessionReady), "every source of the start has opened or failed")
		require.ErrorIs(t, r.stop(), context.Canceled)
		require.Equal(t, 1, r.sink.kinds(signals.SessionReady), "and it is said once")
	})
}

// A report of a source that left the catalog is held back with the rest, and the latest of a source is the one that is
// sent; the reports that wait are at most the sources that a session holds.
func TestPostedReportsCoalesceBySourceAndAreBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		r.sink.holdAll()
		removed := func(id, message string) signals.SessionEvent {
			return signals.SessionEvent{Kind: signals.SessionSource, Source: signals.SourceInfo{
				ID: id, State: signals.StateRemoved, EndedMessage: message,
			}}
		}
		for i := range 2 * maxQueuedOutput {
			require.NoError(t, r.s.Post(t.Context(), removed("fill"+strconv.Itoa(i), "")))
		}
		synctest.Wait()
		require.NoError(t, r.s.Post(t.Context(), removed("gone", "first")))
		require.NoError(t, r.s.Post(t.Context(), removed("gone", "second")))
		require.ErrorIs(t, r.s.Post(t.Context(), signals.SessionEvent{Kind: signals.SessionSummary}), ErrBadSource,
			"only the report of a source is taken")
		require.NoError(t, r.s.Post(t.Context(), removed("gone", "third")), "a source that waits is replaced, not added")
		refused := false
		for i := 0; !refused; i++ {
			require.Less(t, i, MaxSources+maxQueuedOutput+10, "the reports that wait are bounded")
			if err := r.s.Post(t.Context(), removed("s"+strconv.Itoa(i), "")); err != nil {
				require.ErrorIs(t, err, ErrTooManySources)
				refused = true
			}
		}
		require.NoError(t, r.s.Post(t.Context(), removed("gone", "fourth")), "and a report that waits is still replaced")
		r.sink.release()
		synctest.Wait()
		r.sink.mu.Lock()
		var messages []string
		for _, ev := range r.sink.events {
			if ev.Source.ID == "gone" {
				messages = append(messages, ev.Source.EndedMessage)
			}
		}
		r.sink.mu.Unlock()
		require.Equal(t, []string{"fourth"}, messages)
		require.ErrorIs(t, r.stop(), context.Canceled)
	})
}

func TestInspectReadsTheStatesOfTheSourcesInTheLoop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		o := &opener{}
		ref := addWanted(t, r, "a", o.open)
		synctest.Wait()
		var info signals.SourceInfo
		var found, missing bool
		require.NoError(t, r.s.Inspect(t.Context(), func(in Inspector) {
			info, found = in.Info(ref)
			_, ok := in.Info(ref + 99)
			missing = !ok
		}))
		require.True(t, found)
		require.True(t, missing)
		require.Equal(t, "a", info.ID)
		require.Equal(t, signals.StateStreaming, info.State)
		require.True(t, info.Selected)
		require.ErrorIs(t, r.stop(), context.Canceled)
	})
}

func TestARemovalNoteGoesAfterTheLastLineAndAFirstLineBeforeTheFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		o := &opener{}
		r.next++
		def := &NewSubject{PluginID: "p", Subject: podSubject("pod")}
		src := subjectSource(r.next, "a", 1, def, o.open)
		src.ReplayCount = nil
		src.FirstLine = "restarted: the node was drained"
		require.NoError(t, r.s.Add(t.Context(), src))
		require.NoError(t, r.s.Want(t.Context(), r.next, true, false))
		synctest.Wait()
		o.stream(0).write(ts(5, "line"))
		synctest.Wait()
		require.NoError(t, r.s.RemoveWith(t.Context(), r.next, "removed: it left the catalog"))
		synctest.Wait()
		require.Equal(t, []string{"restarted: the node was drained", "line", "removed: it left the catalog"}, r.sink.bodies())
		require.ErrorIs(t, r.stop(), context.Canceled)
	})
}
