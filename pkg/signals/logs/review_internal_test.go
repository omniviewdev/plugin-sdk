package logs

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// A session whose scheduler stops for a reason that is not the host's tells the host that it is over: without a word
// the host would keep a session that sends nothing.
func TestASessionThatFailsReportsItsEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := buildRig(t, []LogSource{pod("a", nil)})
		r.sink.mu.Lock()
		r.sink.sendErr = errors.New("the transport broke")
		r.sink.mu.Unlock()
		r.start()
		r.opener("a").stream(0).write(ts(1, "x"))
		synctest.Wait()
		r.flush()
		ended := r.sink.ended()
		require.Len(t, ended, 1)
		require.Equal(t, signals.EndFailed, ended[0].Cause)
		require.Equal(t, endFailedMessage, ended[0].Message)
		require.NotContains(t, ended[0].Message, "transport", "the sentence holds nothing of the error")
		r.close()
	})
}

// A session that the host closed has no end of its own to report: the host knows.
func TestASessionThatTheHostClosedReportsNoEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newStreamRig(t, []LogSource{pod("a", nil)})
		r.close()
		synctest.Wait()
		require.Empty(t, r.sink.ended())
	})
}

// The frames and the reports of a session are held back until Open has returned.
func TestTheGateHoldsWhatIsSentUntilOpenHasReturned(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inner := newSink(t)
		gate := &gateSink{Sink: inner, open: make(chan struct{})}
		go func() { _ = gate.Report(t.Context(), signals.SessionEvent{Kind: signals.SessionReady}) }()
		synctest.Wait()
		require.Zero(t, inner.kinds(signals.SessionReady), "a report before Open has returned")
		close(gate.open)
		synctest.Wait()
		require.Equal(t, 1, inner.kinds(signals.SessionReady))

		held := &gateSink{Sink: inner, open: make(chan struct{})}
		ctx, cancel := context.WithCancelCause(t.Context())
		done := make(chan error, 1)
		go func() { done <- held.Send(ctx, signals.Frame{}) }()
		synctest.Wait()
		cancel(context.Canceled)
		synctest.Wait()
		require.ErrorIs(t, <-done, context.Canceled, "a frame that waits ends with its context")
	})
}

// A resolver that is stuck holds a permit until it really returns: cancelled calls never leave more than the permits
// running, and a call with none to take is answered at once.
func TestStuckResolversNeverRunBeyondTheirPermits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var running atomic.Int32
		l, err := NewService(ProviderOptions{Resources: map[string]Resource{"core/v1/Pod": {
			Resolve: func(context.Context, ResolveRequest) (*ResolveResult, error) {
				running.Add(1)
				defer running.Add(-1)
				<-release // a resolver that ignores its context
				return &ResolveResult{}, nil
			},
		}}})
		require.NoError(t, err)

		cancels := make([]context.CancelCauseFunc, 0, maxResolvers)
		for range maxResolvers {
			ctx, cancel := context.WithCancelCause(t.Context())
			cancels = append(cancels, cancel)
			go func() { _, _ = l.Open(ctx, openRequest(), newSink(t)) }()
		}
		synctest.Wait()
		require.Equal(t, int32(maxResolvers), running.Load())
		for _, cancel := range cancels {
			cancel(context.Canceled)
		}
		synctest.Wait()
		require.Equal(t, int32(maxResolvers), running.Load(), "cancelling does not stop a resolver that is stuck")

		_, err = l.Open(t.Context(), openRequest(), newSink(t))
		require.Equal(t, signals.FailUnavailable, signals.ProviderErrorKindOf(err), "answered at once")
		_, err = l.Query(t.Context(), rowsQuery(10, signals.OrderNewestFirst, ""))
		require.Equal(t, signals.FailUnavailable, signals.ProviderErrorKindOf(err), "a read has the same permits")
		require.Equal(t, int32(maxResolvers), running.Load(), "and started nothing")

		close(release)
		synctest.Wait()
		require.Zero(t, running.Load())
		s, err := l.Open(t.Context(), openRequest(), newSink(t))
		require.NoError(t, err, "the permits are back once the resolvers have returned")
		require.NoError(t, s.Close(t.Context()))
	})
}

// A source whose buffer is full of lines that are in an open batch is not left waiting for the clock: the batch goes,
// and the credit of its lines is given back, so that a host that takes frames takes every line without a moment
// passing.
func TestAFullSourceBufferSealsTheBatchWithoutWaitingForTheClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const lines = 384
		r := newStreamRig(t, []LogSource{pod("a", nil)}, func(req *signals.OpenRequest) { req.Follow = false })
		r.sink.hold()
		stream := r.opener("a").stream(0)
		go func() {
			for i := 1; i <= lines; i++ {
				stream.write(ts(i, strings.Repeat("x", 32<<10)))
			}
			stream.end()
		}()
		synctest.Wait()
		r.sink.release()
		synctest.Wait()
		require.Equal(t, lines, r.sink.rows(), "every line, and the clock was never advanced")
		ended := r.sink.ended()
		require.Len(t, ended, 1, "and the session that does not follow ends")
		require.Equal(t, signals.EndCompleted, ended[0].Cause)
		r.close()
	})
}

// An update of the same instance says it all again: a source that was not ready is tried again, and a selection that
// its new description meets covers it.
func TestAnUpdateOfTheSameInstanceTriesAnUnreadySourceAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := buildRig(t, []LogSource{pod("a", nil)})
		o := r.opener("a")
		o.mu.Lock()
		o.err = ErrSourceNotReady
		o.mu.Unlock()
		r.start()
		require.Equal(t, 1, o.opens())
		o.mu.Lock()
		o.err = nil
		o.mu.Unlock()
		r.event(SourceEvent{Type: SourceUpdated, Source: pod("a", nil), Reason: "the container is ready"})
		require.Equal(t, 2, o.opens(), "the update of the same instance opens it again")
		r.close()
	})
}

func TestAnUpdateOfTheSameInstanceEvaluatesTheSelectionAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newStreamRig(t, []LogSource{pod("a", nil)}, func(req *signals.OpenRequest) {
			req.Selection = signals.Selection{Rules: []signals.SourceRule{{Text: "pod b"}}}
		})
		require.Zero(t, r.opener("a").opens(), "the rule does not cover it")
		renamed := pod("a", nil)
		renamed.Label = "pod b"
		r.event(SourceEvent{Type: SourceUpdated, Source: renamed})
		require.Equal(t, 1, r.opener("a").opens(), "its new label meets the rule")
		r.close()
	})
}
