package logs

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// end ends the stream as a source does that has no more to say: the reader gets the end of the file.
func (p *pipeStream) end() { _ = p.w.Close() }

// replacement is a source that takes the place of another, with a subject of its own.
func replacement(ref SourceRef, id string, o *opener) Source {
	def := &NewSubject{PluginID: "p", Subject: podSubject("pod-" + id + "-" + strconv.Itoa(int(ref)))}
	src := subjectSource(ref, id, SubjectRef(ref), def, o.open)
	src.ReplayCount = nil
	return src
}

// A new instance of a source waits for the stream of the old one to end: the last lines of a container that crashed are
// what the viewer is looking for. The new stream opens when the old has ended, and its lines come after the old's.
func TestAReplacementOpensWhenTheOldStreamEndsAndItsLinesComeAfter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		old, next := &opener{}, &opener{}
		first := r.source("a", old)
		synctest.Wait()
		old.stream(0).write(ts(1, "old one"))
		synctest.Wait()

		r.next++
		second := r.next
		require.NoError(t, r.s.Replace(t.Context(), first, replacement(second, "a", next), true, false))
		synctest.Wait()
		require.Equal(t, 0, next.opens(), "the old stream has not finished")
		select {
		case <-old.stream(0).closed:
			t.Fatal("the old stream was cut when the new instance was announced")
		default:
		}

		old.stream(0).write(ts(2, "old two, the last line"))
		old.stream(0).end()
		synctest.Wait()
		require.Equal(t, 1, next.opens(), "the old stream ended, and the new one opens")
		next.stream(0).write(ts(3, "new"))
		synctest.Wait()
		r.clock.Advance(signals.BatchDelay)
		synctest.Wait()
		require.Equal(t, []string{"old one", "old two, the last line", "new"}, r.sink.bodies())
		require.ErrorIs(t, r.stop(), context.Canceled)
	})
}

// An old stream that does not end is cut at its grace, which is read from the clock that the session is given, and the
// new instance opens then.
func TestAReplacementCutsAnOldStreamThatDoesNotEndAtItsGrace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		old, next := &opener{}, &opener{}
		first := r.source("a", old)
		synctest.Wait()
		r.next++
		require.NoError(t, r.s.Replace(t.Context(), first, replacement(r.next, "a", next), true, false))
		synctest.Wait()
		r.clock.Advance(ReplaceGrace - 1)
		synctest.Wait()
		require.Equal(t, 0, next.opens(), "the grace has not passed")
		r.clock.Advance(1)
		synctest.Wait()
		require.Equal(t, 1, next.opens(), "the grace has passed")
		select {
		case <-old.stream(0).closed:
		default:
			t.Fatal("the old stream was not cut at the grace")
		}
		require.ErrorIs(t, r.stop(), context.Canceled)
	})
}

// A replacement that the tables have no room for is refused when it is announced, and the old source goes on as it was.
func TestAReplacementThatTheTablesCannotHoldIsRefusedAndTheOldSourceGoesOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		labels := make([]signals.Label, signals.MaxLabels)
		for i := range labels {
			labels[i] = signals.Label{
				Key: "label-" + strconv.Itoa(i), Value: strings.Repeat("v", signals.MaxSourceLabelValueBytes),
			}
		}
		var accepted []SourceRef
		var refusal error
		for i := 1; i <= 2400 && refusal == nil; i++ {
			src := replacement(SourceRef(i), strconv.Itoa(i), &opener{})
			src.Intro.Labels = labels
			if refusal = r.s.Add(t.Context(), src); refusal == nil {
				accepted = append(accepted, SourceRef(i))
			}
		}
		require.ErrorIs(t, refusal, ErrTablesFull)
		heavy := replacement(SourceRef(5000), "next", &opener{})
		heavy.Intro.Labels = labels
		require.ErrorIs(t, r.s.Replace(t.Context(), accepted[0], heavy, true, false), ErrTablesFull)
		found := false
		require.NoError(t, r.s.Inspect(t.Context(), func(in Inspector) { _, found = in.Info(accepted[0]) }))
		require.True(t, found, "the old source is still there")
		require.ErrorIs(t, r.stop(), context.Canceled)
	})
}

// The summary of a session whose sink does not take it is one, with the latest counts, however many intervals pass.
func TestOneSummaryWaitsBehindAStalledSinkWithTheLatestCounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		r.sink.holdAll()
		const intervals = 40
		for i := 1; i <= intervals; i++ {
			require.NoError(t, r.s.SetCatalog(t.Context(), CatalogInfo{Total: i, Revision: uint64(i)}))
			synctest.Wait()
			r.clock.Advance(SummaryInterval)
			synctest.Wait()
		}
		r.sink.release()
		synctest.Wait()
		got := r.sink.summaries()
		require.LessOrEqual(t, len(got), 2, "one that the sender holds, and one that waits")
		require.Equal(t, intervals, *got[len(got)-1].Total, "the one that waited has the latest counts")
		require.ErrorIs(t, r.stop(), context.Canceled)
	})
}
