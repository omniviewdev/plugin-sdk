package logs

import (
	"context"
	"io"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// end ends the stream as a source does that has no more to say: the reader gets the end of the file.
func (p *pipeStream) end() { _ = p.w.Close() }

// replacement is a source that takes the place of another, with a subject of its own.
func replacement(ref SourceRef, id string, o *opener) Source { return replacementOpen(ref, id, o.open) }

func replacementOpen(ref SourceRef, id string, open openFunc) Source {
	def := &NewSubject{PluginID: "p", Subject: podSubject("pod-" + id + "-" + strconv.Itoa(int(ref)))}
	src := subjectSource(ref, id, SubjectRef(ref), def, open)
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

// A second new instance that comes while the first waits takes its place: the latest instance of a source is the one
// that opens, and the one that never opened is never read.
func TestALaterInstanceTakesThePlaceOfOneThatWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		old, b, c := &opener{}, &opener{}, &opener{}
		first := r.source("a", old)
		synctest.Wait()
		old.stream(0).write(ts(1, "old"))
		synctest.Wait()

		r.next++
		second := r.next
		require.NoError(t, r.s.Replace(t.Context(), first, replacement(second, "a", b), true, false))
		r.next++
		require.NoError(t, r.s.Replace(t.Context(), second, replacement(r.next, "a", c), true, false),
			"the instance that came last is admitted in the place of the one that waits")
		synctest.Wait()
		old.stream(0).end()
		synctest.Wait()
		require.Zero(t, b.opens(), "an instance that was replaced before it opened is never read")
		require.Equal(t, 1, c.opens())
		c.stream(0).write(ts(3, "newest"))
		synctest.Wait()
		r.clock.Advance(signals.BatchDelay)
		synctest.Wait()
		require.Equal(t, []string{"old", "newest"}, r.sink.bodies())
		inLoop(t, r.s, func() { require.Zero(t, r.s.held, "nothing is held for a replacement that is done") })
		require.ErrorIs(t, r.stop(), context.Canceled)
	})
}

// countingOpener opens streams that count how many are open at once.
type countingOpener struct {
	opener
	live, most atomic.Int64
}

func (o *countingOpener) open(ctx context.Context, req StreamRequest) (io.ReadCloser, error) {
	rc, err := o.opener.open(ctx, req)
	if err != nil {
		return nil, err
	}
	if n := o.live.Add(1); n > o.most.Load() {
		o.most.Store(n)
	}
	return &countedStream{ReadCloser: rc, live: &o.live}, nil
}

type countedStream struct {
	io.ReadCloser
	live *atomic.Int64
	once sync.Once
}

func (c *countedStream) Close() error {
	c.once.Do(func() { c.live.Add(-1) })
	return c.ReadCloser.Close()
}

// However many new instances come while the old stream runs, the source has one reader, and one new instance opens, the
// latest, once the old has been cut at its grace; the replacements do not pile up.
func TestARapidSuccessionOfInstancesNeverHasMoreThanOneReaderOfASource(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const rounds, burst = 3, 1000
		r := startSched(t)
		o := &countingOpener{}
		r.next++
		prev := r.next
		require.NoError(t, r.s.Add(t.Context(), replacementOpen(prev, "a", o.open)))
		require.NoError(t, r.s.Want(t.Context(), prev, true, false))
		synctest.Wait()
		require.Equal(t, 1, o.opens())
		for round := 1; round <= rounds; round++ {
			for range burst {
				r.next++
				require.NoError(t, r.s.Replace(t.Context(), prev, replacementOpen(r.next, "a", o.open), true, false))
				prev = r.next
			}
			synctest.Wait()
			require.Equal(t, round, o.opens(), "the instances that came while the old stream ran were never read")
			r.clock.Advance(ReplaceGrace)
			synctest.Wait()
			require.Equal(t, round+1, o.opens(), "the old stream was cut, and the latest instance opened, once")
			require.Equal(t, int64(1), o.most.Load(), "a source never has two readers")
		}
		inLoop(t, r.s, func() { require.Zero(t, r.s.held, "nothing is held for a replacement that is done") })
		require.ErrorIs(t, r.stop(), context.Canceled)
	})
}

// stuckStream is a stream that ignores its close: Read waits for release.
type stuckStream struct{ release chan struct{} }

func (s *stuckStream) Read([]byte) (int, error) { <-s.release; return 0, io.EOF }
func (*stuckStream) Close() error               { return nil }

// An old reader that does not stop when it is cut holds its source and no more: the new instance opens when it has
// returned, and not before, and the reader that holds is counted.
func TestAReaderThatIgnoresItsCutHoldsItsSourceUntilItReturns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		release := make(chan struct{})
		next := &opener{}
		r.next++
		first := r.next
		stuck := func(context.Context, StreamRequest) (io.ReadCloser, error) {
			return &stuckStream{release: release}, nil
		}
		require.NoError(t, r.s.Add(t.Context(), replacementOpen(first, "a", stuck)))
		require.NoError(t, r.s.Want(t.Context(), first, true, false))
		synctest.Wait()
		r.next++
		require.NoError(t, r.s.Replace(t.Context(), first, replacement(r.next, "a", next), true, false))
		r.clock.Advance(ReplaceGrace)
		synctest.Wait()
		require.Zero(t, next.opens(), "the old reader has not returned")
		require.Equal(t, int64(1), r.s.Stuck())
		close(release)
		synctest.Wait()
		require.Equal(t, 1, next.opens(), "the old reader has returned")
		require.Zero(t, r.s.Stuck())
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
