package signalsplugin_test

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalsplugin "github.com/omniviewdev/plugin-sdk/pkg/signals/plugin"
)

// stubborn is a host's sink whose last report does not return by itself: it waits for its context to end (honest), or
// for the test to let it go, whatever its context says.
type stubborn struct {
	honest   bool
	release  chan struct{}
	returned chan struct{}
}

func newStubborn(honest bool) *stubborn {
	return &stubborn{honest: honest, release: make(chan struct{}), returned: make(chan struct{})}
}

func (s *stubborn) Next() signals.Stream {
	panic("the client never asks a host's sink for the numbers of a frame")
}

func (s *stubborn) Send(context.Context, signals.Frame) error { return nil }

func (s *stubborn) Report(ctx context.Context, e signals.SessionEvent) error {
	if e.Kind != signals.SessionEnded {
		return nil
	}
	if s.honest {
		<-ctx.Done()
	} else {
		<-s.release
	}
	close(s.returned)
	return nil
}

// Close waits for the sinks until its context ends, and then cancels the context of their last report too, and returns
// without waiting for a sink: a sink that returns when its context ends leaves nothing behind, and one that does not is
// the only goroutine left, counted, and Close says so.
func TestCloseCancelsTheLastReportOfASinkWhenItsContextEnds(t *testing.T) {
	for name, honest := range map[string]bool{"a sink that honours its context": true, "a sink that ignores it": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				sc := newScript(t)
				sink := newStubborn(honest)
				res := openAsync(t.Context(), sc.client, sink)
				sc.answer(t, <-sc.conn.streams, res, nil)
				ctx, cancel := context.WithCancel(t.Context())
				closed := make(chan error, 1)
				go func() { closed <- sc.client.Close(ctx) }()
				synctest.Wait()
				select {
				case err := <-closed:
					t.Fatalf("Close returned before its context ended or the sink returned: %v", err)
				default:
				}
				cancel()
				err := <-closed
				if honest {
					// The sink may not have run since its context ended, so Close may count it; it returns all the same.
					<-sink.returned
					synctest.Wait()
					require.Zero(t, signalsplugin.HeldSinks(sc.client))
					return
				}
				require.Error(t, err, "Close says that a sink holds a goroutine")
				require.Equal(t, 1, signalsplugin.HeldSinks(sc.client), "the goroutine that is left is in the sink")
				close(sink.release)
				<-sink.returned
				synctest.Wait()
				require.Zero(t, signalsplugin.HeldSinks(sc.client))
			})
		})
	}
}

// A plugin that says that a session is open before the host has sent its open has guessed its number: that breaks the
// protocol and ends the stream, and the open fails, with an error and no session, whatever its caller does.
func TestAnOpenedForASessionWhoseOpenWasNotSentEndsTheStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sc := newScript(t)
		defer sc.client.Close(t.Context())
		// The plugin reads nothing: the writer holds one open, and the output holds the others.
		const sent = signals.OutputBuffer + 1
		for range sent {
			openAsync(t.Context(), sc.client, newRecorder())
		}
		stream := <-sc.conn.streams
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		rec := newRecorder()
		res := openAsync(ctx, sc.client, rec)
		synctest.Wait()
		stream.send(t, openedOut(sent+1)) // the number of the open that waits for room
		stream.send(t, frameOut(sent+1, scriptFrame(t, 1, true, "x")))
		synctest.Wait()
		cancel()
		o := <-res
		require.Error(t, o.err, "an open that was not sent fails")
		require.Nil(t, o.session)
		<-stream.clientCtx.Done() // the stream ended
		synctest.Wait()
		require.Empty(t, rec.frames, "the sink of the open heard nothing")
		require.Empty(t, rec.events, "the sink of the open heard nothing")
	})
}

// A provider that sends more than the first credit of its session from inside Open has the frame that does not fit
// refused at once: the host takes nothing of a session before it is open, so the frame would wait for ever.
func TestASendBeyondTheFirstCreditInsideOpenIsRefusedAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		refused := make(chan error, 1)
		r := newRig(t, func(ctx context.Context, _ signals.OpenRequest, sink signals.Sink) (signals.Session, error) {
			refused <- sendUntilRefused(ctx, t, sink)
			return newLiveSession(), nil
		})
		defer r.client.Close(t.Context())
		rec := newRecorder()
		_, err := r.client.Open(t.Context(), logsRequest("prod"), rec)
		require.NoError(t, err)
		requireRule(t, <-refused, signals.RuleStream)
		<-rec.frames // what fitted in the first credit is delivered
	})
}

// sendUntilRefused sends big frames until the sink refuses one, and returns why.
func sendUntilRefused(ctx context.Context, t testing.TB, sink signals.Sink) error {
	for i := 0; ; i++ {
		if err := sink.Send(ctx, logsFrame(t, sink, i == 0, 0, 1, bigBody())); err != nil {
			return err
		}
	}
}

// Sessions that the plugin ends while it holds back the answer to a call free their places once their sinks are done:
// the calls fail at the end, and the stream waits for a bounded number of such answers. A plugin that holds back
// more has its stream retired.
func TestSessionsEndedWithAnAnswerHeldBackFreeTheirPlaces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sc := newScript(t)
		defer sc.client.Close(t.Context())
		var stream *pipeStream
		endWithACallUnanswered := func() {
			res := openAsync(t.Context(), sc.client, newRecorder())
			if stream == nil {
				stream = <-sc.conn.streams
			}
			_, session, id := sc.answer(t, stream, res, nil)
			updated := make(chan error, 1)
			go func() {
				_, err := session.Update(t.Context(), signals.DefaultSelection())
				updated <- err
			}()
			require.NotNil(t, stream.recvInput(t).GetUpdate())
			stream.send(t, eventOut(id, endedEvent(signals.EndCompleted)))
			require.ErrorIs(t, <-updated, signals.ErrSessionEnded, "the call fails when its session ends")
		}
		for range signalsplugin.MaxLateAnswers {
			endWithACallUnanswered()
		}
		synctest.Wait()
		require.Zero(t, signalsplugin.HeldSessions(sc.client), "the ended sessions hold no place")
		require.NoError(t, stream.clientCtx.Err())
		endWithACallUnanswered()
		synctest.Wait()
		require.Error(t, stream.clientCtx.Err(), "past the answers that a stream waits for, it is retired")
	})
}
