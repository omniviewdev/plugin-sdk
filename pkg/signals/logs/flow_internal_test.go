package logs

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
)

// asker asks a flow for credit on a goroutine of its own and says when it has it.
type asker struct {
	got atomic.Bool
	err atomic.Value
}

func ask(ctx context.Context, f *flow, src SourceRef, n int64) *asker {
	a := &asker{}
	go func() {
		if err := f.acquire(ctx, src, n); err != nil {
			a.err.Store(err)
			return
		}
		a.got.Store(true)
	}()
	return a
}

func TestFlowAdmitsWhatFitsAndHoldsWhatDoesNot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFlow(100, 100)
		require.NoError(t, f.acquire(t.Context(), 1, 60))
		require.NoError(t, f.acquire(t.Context(), 2, 40))
		blocked := ask(t.Context(), f, 3, 1)
		synctest.Wait()
		require.False(t, blocked.got.Load(), "the session holds all of its credit")
		require.Equal(t, 1, f.waiting())
		f.release(1, 60)
		synctest.Wait()
		require.True(t, blocked.got.Load())
		total, source := f.held(3)
		require.EqualValues(t, 41, total)
		require.EqualValues(t, 1, source)
		f.release(2, 40)
		f.release(3, 1)
	})
}

// A source holds at most its share, and what it asks for beyond it waits, whatever the session still has.
func TestASourceHoldsAtMostItsShare(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFlow(100, 40)
		require.NoError(t, f.acquire(t.Context(), 1, 40))
		over := ask(t.Context(), f, 1, 1)
		synctest.Wait()
		require.False(t, over.got.Load(), "the source holds its share and the session has 60 left")
		total, _ := f.held(1)
		require.EqualValues(t, 40, total)
		f.release(1, 40)
		synctest.Wait()
		require.True(t, over.got.Load())
	})
}

// One source that asks for more than its share does not hold up the others: what waits is served in order, and a
// request that cannot be served for its source's share is passed over, not waited behind.
func TestANoisySourceDoesNotStarveAQuietOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFlow(100, 40)
		require.NoError(t, f.acquire(t.Context(), 1, 40))
		noisy := ask(t.Context(), f, 1, 10) // first in the queue, and its source is at its share
		synctest.Wait()
		quiet := ask(t.Context(), f, 2, 30)
		synctest.Wait()
		require.False(t, noisy.got.Load())
		require.True(t, quiet.got.Load(), "the quiet source gets what the session has left, ahead of the noisy one")
		f.release(1, 40)
		synctest.Wait()
		require.True(t, noisy.got.Load())
	})
}

func TestWhatWaitsIsServedInTheOrderItAsked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFlow(100, 100)
		require.NoError(t, f.acquire(t.Context(), 9, 100))
		first := ask(t.Context(), f, 1, 60)
		synctest.Wait()
		second := ask(t.Context(), f, 2, 50)
		synctest.Wait()
		third := ask(t.Context(), f, 3, 10)
		synctest.Wait()
		f.release(9, 100)
		synctest.Wait()
		require.True(t, first.got.Load())
		require.False(t, second.got.Load(), "60 and 50 do not fit together")
		require.False(t, third.got.Load(), "10 fits, but it does not pass a request that waits for the room of the session")
		f.release(1, 60)
		synctest.Wait()
		require.True(t, second.got.Load())
		require.True(t, third.got.Load())
	})
}

func TestARequestLargerThanTheBudgetIsAdmittedWhenNothingIsHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFlow(100, 40)
		require.NoError(t, f.acquire(t.Context(), 1, 500), "a request that no budget could hold is not left waiting for ever")
		next := ask(t.Context(), f, 2, 1)
		synctest.Wait()
		require.False(t, next.got.Load(), "and it holds the budget until it is released")
		f.release(1, 500)
		synctest.Wait()
		require.True(t, next.got.Load())
	})
}

func TestAWaitEndsWithItsContextAndHoldsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFlow(100, 100)
		require.NoError(t, f.acquire(t.Context(), 1, 100))
		ctx, cancel := context.WithCancelCause(t.Context())
		blocked := ask(ctx, f, 2, 10)
		synctest.Wait()
		require.Equal(t, 1, f.waiting())
		cause := errors.New("the session ended")
		cancel(cause)
		synctest.Wait()
		err, _ := blocked.err.Load().(error)
		require.ErrorIs(t, err, cause)
		require.Zero(t, f.waiting(), "a request that gave up is not served later")
		f.release(1, 100)
		total, _ := f.held(2)
		require.Zero(t, total)
	})
}

// What is held is never more than the budget and a request, in whatever order sources ask and release.
func TestWhatIsHeldNeverPassesTheBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const total, share = 100, 40
		f := newFlow(total, share)
		ctx, cancel := context.WithCancel(t.Context())
		sizes := []int64{7, 31, 40, 3, 25, 12}
		var asks []*asker
		for i, n := range sizes {
			asks = append(asks, ask(ctx, f, SourceRef(i%3+1), n))
			synctest.Wait()
			used, _ := f.held(0)
			require.LessOrEqual(t, used, int64(total))
		}
		for i, n := range sizes {
			if asks[i].got.Load() {
				f.release(SourceRef(i%3+1), n)
				synctest.Wait()
				used, _ := f.held(0)
				require.LessOrEqual(t, used, int64(total))
			}
		}
		cancel()
		synctest.Wait()
	})
}
