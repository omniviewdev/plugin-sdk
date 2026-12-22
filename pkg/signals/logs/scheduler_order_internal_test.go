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

const caughtUpKind = string(signals.SessionCaughtUp)

// replaySource is a source with two lines of replay.
func replaySource(o *opener) Source {
	def := &NewSubject{PluginID: "p", Subject: podSubject("replayed")}
	src := subjectSource(1, "a", 1, def, o.open)
	src.ReplayCount = func(context.Context, StreamRequest) (int64, error) { return 2, nil }
	return src
}

// The event that says a source caught up comes after the last line of its replay and before the first live line, even
// when both came in one chunk of the stream (logs v2's replay_test: the replay in a frame, the event, then the live
// line in a frame).
func TestTheCaughtUpEventComesBetweenTheLastReplayLineAndTheFirstLiveLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		o := &opener{}
		require.NoError(t, r.s.Add(t.Context(), replaySource(o)))
		require.NoError(t, r.s.Want(t.Context(), 1, true, false))
		synctest.Wait()
		o.stream(0).write(ts(1, "replayed 1") + ts(2, "replayed 2") + ts(3, "live"))
		synctest.Wait()
		r.clock.Advance(signals.BatchDelay)
		synctest.Wait()
		require.Equal(t, []string{"frame[replayed 1|replayed 2]", caughtUpKind, "frame[live]"},
			keepOnly(r.sink.framesInOrder(), caughtUpKind, "frame["))
		require.ErrorIs(t, r.stop(), context.Canceled)
	})
}

// It is so when the output has no room for the event as the replay ends: the live lines wait behind it.
func TestTheCaughtUpEventStillComesFirstWhenTheOutputHasNoRoomForIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		r.sink.holdAll()
		busy, o := &opener{}, &opener{}
		def := &NewSubject{PluginID: "p", Subject: podSubject("busy")}
		busySource := subjectSource(2, "busy", 2, def, busy.open)
		busySource.ReplayCount = nil // it reports no caught-up event
		require.NoError(t, r.s.Add(t.Context(), busySource))
		require.NoError(t, r.s.Want(t.Context(), 2, true, false))
		synctest.Wait()
		for i := range maxQueuedOutput + 6 {
			busy.stream(0).write(ts(i+1, "busy "+strconv.Itoa(i)))
			synctest.Wait()
			r.clock.Advance(signals.BatchDelay)
			synctest.Wait()
		}
		require.Greater(t, r.s.outLen(), maxQueuedOutput, "the output is full")

		require.NoError(t, r.s.Add(t.Context(), replaySource(o)))
		require.NoError(t, r.s.Want(t.Context(), 1, true, false))
		r.clock.Advance(StartInterval)
		synctest.Wait()
		o.stream(0).write(ts(1, "replayed 1") + ts(2, "replayed 2") + ts(3, "live") + ts(4, "live 2"))
		synctest.Wait()
		r.sink.release()
		synctest.Wait()
		r.clock.Advance(signals.BatchDelay)
		synctest.Wait()
		got := keepOnly(r.sink.framesInOrder(), caughtUpKind, "frame[replayed", "frame[live")
		require.Equal(t, []string{"frame[replayed 1|replayed 2]", caughtUpKind, "frame[live|live 2]"}, got)
		require.ErrorIs(t, r.stop(), context.Canceled)
	})
}

// keepOnly keeps the entries that are one of the words or start with one that ends in a bracket.
func keepOnly(all []string, words ...string) []string {
	var out []string
	for _, e := range all {
		for _, w := range words {
			if e == w || (strings.HasSuffix(w, "[") || strings.HasPrefix(w, "frame[")) && strings.HasPrefix(e, w) {
				out = append(out, e)
				break
			}
		}
	}
	return out
}

// Behind a sink that takes nothing, the removal of every source waits in an ordered queue, the output stays within its
// bound, and when the sink takes what is queued every retirement comes after the last line of its source.
func TestRemovalsBehindAStalledSinkWaitInOrderAndRetireAfterTheirLines(t *testing.T) {
	const sources = 5000
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		r.sink.holdAll()
		for i := 1; i <= sources; i++ {
			ref, id := SourceRef(i), strconv.Itoa(i)
			def := &NewSubject{PluginID: "p", Subject: podSubject("pod-" + id)}
			open := lineOpen(ts(1, "first "+id) + ts(2, "last "+id))
			src := subjectSource(ref, id, SubjectRef(ref), def, open)
			src.ReplayCount = nil // no report of having caught up waits for the output
			require.NoError(t, r.s.Add(t.Context(), src))
			require.NoError(t, r.s.Want(t.Context(), ref, true, false))
			r.clock.Advance(StartInterval)
			synctest.Wait()
		}
		// The lines of 5,000 sources fill the output, whose frames are bounded by the flow budget and not by this.
		items, size := r.s.outLen(), r.s.outBytes()
		require.Greater(t, items, maxQueuedOutput)
		for i := 1; i <= sources; i++ {
			require.NoError(t, r.s.Remove(t.Context(), SourceRef(i)))
		}
		synctest.Wait()
		require.LessOrEqual(t, r.s.outLen(), items+2, "the removals add nothing to a full output")
		require.LessOrEqual(t, r.s.outBytes(), size+signals.MaxBatchBytes)

		r.sink.release()
		synctest.Wait()
		retired := 0
		for _, ret := range r.sink.retirements() {
			retired += len(ret.Sources)
		}
		require.Equal(t, sources, retired, "every source was retired")
		subjects, held := r.sink.tableEntries()
		require.Zero(t, subjects+held)
		require.Equal(t, sources*2, r.sink.rows(), "and no line was lost")
		require.ErrorIs(t, r.stop(), context.Canceled, "a line of a source that was retired would have ended the session")
	})
}

// The bytes of the tables are reserved when a source is added, and given back when the sink has retired it: a source
// that would take the tables past their bytes is refused, and the session goes on.
func TestTheBytesOfTheTablesAreReservedAtAdd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		labels := make([]signals.Label, signals.MaxLabels)
		for i := range labels {
			value := strings.Repeat("v", signals.MaxSourceLabelValueBytes)
			labels[i] = signals.Label{Key: "label-" + strconv.Itoa(i), Value: value}
		}
		var accepted []SourceRef
		var refusal error
		for i := 1; i <= 2400 && refusal == nil; i++ {
			ref, id := SourceRef(i), strconv.Itoa(i)
			def := &NewSubject{PluginID: "p", Subject: podSubject("pod-" + id)}
			src := subjectSource(ref, id, SubjectRef(ref), def, lineOpen(ts(1, "x")))
			src.Intro.Labels = labels
			if refusal = r.s.Add(t.Context(), src); refusal != nil {
				break
			}
			accepted = append(accepted, ref)
			require.NoError(t, r.s.Want(t.Context(), ref, true, false))
			r.clock.Advance(StartInterval)
			synctest.Wait()
		}
		require.ErrorIs(t, refusal, ErrTablesFull)
		require.Less(t, len(accepted), 2400)
		require.Greater(t, len(accepted), 1500, "what is reserved is what the entries weigh, not more")
		require.LessOrEqual(t, r.sink.tableBytes(), signals.MaxSessionTableBytes)

		for _, ref := range accepted[:10] {
			require.NoError(t, r.s.Remove(t.Context(), ref))
		}
		synctest.Wait()
		src := subjectSource(5000, "again", 5000, &NewSubject{PluginID: "p", Subject: podSubject("pod-again")}, nil)
		src.Intro.Labels = labels
		require.NoError(t, r.s.Add(t.Context(), src), "the entries that were retired make room")
		require.ErrorIs(t, r.stop(), context.Canceled, "no frame was refused for the bytes of the tables")
	})
}
