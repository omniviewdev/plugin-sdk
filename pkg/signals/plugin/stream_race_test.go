package signalsplugin_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/log/logtest"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalsplugin "github.com/omniviewdev/plugin-sdk/pkg/signals/plugin"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

func openedOut(session uint64) *signalspb.OpenOutput {
	return &signalspb.OpenOutput{Session: session, Output: &signalspb.OpenOutput_Opened{Opened: &signalspb.Opened{}}}
}

func updateOut(session, call uint64, code codes.Code) *signalspb.OpenOutput {
	update := &signalspb.UpdateOutput{
		Call: call, Result: &signalspb.UpdateOutput_Applied{Applied: &signalspb.SelectionResult{Revision: 1, Limit: 1}},
	}
	if code != codes.OK {
		failed := &signalspb.Failure{Code: int32(code)}
		update.Result = &signalspb.UpdateOutput_Failed{Failed: failed}
	}
	return &signalspb.OpenOutput{Session: session, Output: &signalspb.OpenOutput_Update{Update: update}}
}

// openAsync opens a session through the client in a goroutine of its own, and returns where its result comes.
func openAsync(ctx context.Context, client *signalsplugin.Client, sink signals.Sink) <-chan opening {
	res := make(chan opening, 1)
	go func() {
		s, err := client.Open(ctx, logsRequest("prod"), sink)
		res <- opening{s, err}
	}()
	return res
}

// quitter is a host's sink that refuses every frame, and takes every report.
type quitter struct {
	sends  atomic.Int64
	events chan signals.SessionEvent
}

func newQuitter() *quitter { return &quitter{events: make(chan signals.SessionEvent, 16)} }

var errQuit = errors.New("the consumer quit")

func (q *quitter) Next() signals.Stream {
	panic("the client never asks a host's sink for the numbers of a frame")
}

func (q *quitter) Send(context.Context, signals.Frame) error {
	q.sends.Add(1)
	return errQuit
}

func (q *quitter) Report(_ context.Context, e signals.SessionEvent) error {
	q.events <- e
	return nil
}

// Opens that race are numbered and sent one at a time: the plugin ends the stream for a number that is not above every
// number before it, so an open that is held between its number and its send holds back the opens after it.
func TestOpensThatRaceReachThePluginInTheOrderOfTheirNumbers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sc := newScript(t)
		defer sc.client.Close(t.Context())
		parked, release := make(chan struct{}), make(chan struct{})
		signalsplugin.SetIssuedHook(sc.client, func(id uint64) {
			if id == 1 {
				close(parked)
				<-release
			}
		})
		const opens = 8
		results := []<-chan opening{openAsync(t.Context(), sc.client, newRecorder())}
		stream := <-sc.conn.streams
		<-parked
		for range opens - 1 {
			results = append(results, openAsync(t.Context(), sc.client, newRecorder()))
		}
		synctest.Wait()
		close(release)
		var last uint64
		for range opens {
			in := stream.recvInput(t)
			require.NotNil(t, in.GetOpen())
			require.Greater(t, in.GetSession(), last, "the opens reach the plugin in the order of their numbers")
			last = in.GetSession()
			stream.send(t, openedOut(last))
		}
		for _, res := range results {
			require.NoError(t, (<-res).err)
		}
		require.NoError(t, stream.clientCtx.Err())
	})
}

// An open that gives up before it is sent is dropped by the host: the plugin never heard of it, so it is told nothing,
// and the session holds no place.
func TestAnOpenThatWasNeverSentIsDroppedWithoutAClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sc := newScript(t)
		defer sc.client.Close(t.Context())
		// The plugin reads nothing yet: the writer holds one open, and the output holds the others.
		const sent = signals.OutputBuffer + 1
		results := make([]<-chan opening, 0, sent)
		for range sent {
			results = append(results, openAsync(t.Context(), sc.client, newRecorder()))
		}
		stream := <-sc.conn.streams
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		gaveUp := openAsync(ctx, sc.client, newRecorder())
		synctest.Wait()
		cancel()
		require.ErrorIs(t, (<-gaveUp).err, context.Canceled)
		synctest.Wait() // its delivery, which had nothing to deliver, returns
		require.Equal(t, sent, signalsplugin.HeldSessions(sc.client), "the open that was never sent holds no place")
		for range sent {
			in := stream.recvInput(t)
			require.NotNil(t, in.GetOpen())
			stream.send(t, openedOut(in.GetSession()))
		}
		for _, res := range results {
			require.NoError(t, (<-res).err)
		}
		synctest.Wait()
		select {
		case data := <-stream.toServer:
			t.Fatalf("the host sent a message for a session that the plugin never heard of: %x", data)
		default:
		}
		require.NoError(t, stream.clientCtx.Err())
	})
}

// A sink is not called before the plugin has said that its session is open, so a sink that refuses a frame that came
// early ends the session that opened, as it would any other, and nothing else.
func TestASinkIsNotCalledBeforeItsSessionIsOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sc := newScript(t)
		defer sc.client.Close(t.Context())
		sink := newQuitter()
		res := openAsync(t.Context(), sc.client, sink)
		stream := <-sc.conn.streams
		id := stream.recvInput(t).GetSession()
		stream.send(t, frameOut(id, scriptFrame(t, 1, true, "early")))
		synctest.Wait()
		require.Zero(t, sink.sends.Load(), "nothing is handed to the sink before the plugin says that the session is open")
		stream.send(t, openedOut(id))
		require.NoError(t, (<-res).err)
		nextCloseOf(t, stream, id) // the sink refused the frame, and the plugin is told to close
		stream.send(t, eventOut(id, endedEvent(signals.EndClosed)))
		end := <-sink.events
		require.Equal(t, signals.EndClosed, end.Cause)
		require.Equal(t, "the host stopped taking what the session sent", end.Message)
		require.Equal(t, int64(1), sink.sends.Load())
		synctest.Wait()
		require.NoError(t, stream.clientCtx.Err(), "the stream is as it was")
	})
}

// One rule: a sink hears nothing of a session unless Open returned it.
func TestAnOpenThatFailsTellsTheSinkNothing(t *testing.T) {
	cases := map[string]func(t *testing.T, stream *pipeStream, id uint64, cancel context.CancelFunc){
		"the plugin refuses it": func(t *testing.T, stream *pipeStream, id uint64, _ context.CancelFunc) {
			stream.send(t, frameOut(id, scriptFrame(t, 1, true, "early")))
			stream.send(t, &signalspb.OpenOutput{Session: id, Output: &signalspb.OpenOutput_Refused{
				Refused: &signalspb.Failure{Code: int32(codes.NotFound)},
			}})
		},
		"the stream ends before the session opens": func(t *testing.T, stream *pipeStream, id uint64, _ context.CancelFunc) {
			stream.send(t, frameOut(id, scriptFrame(t, 1, true, "early")))
			synctest.Wait()
			stream.closeWith(status.Error(codes.Unavailable, "gone"))
		},
		"the caller gives up": func(t *testing.T, stream *pipeStream, id uint64, cancel context.CancelFunc) {
			stream.send(t, frameOut(id, scriptFrame(t, 1, true, "early")))
			synctest.Wait()
			cancel()
			nextCloseOf(t, stream, id)
			stream.send(t, openedOut(id))
			stream.send(t, frameOut(id, scriptFrame(t, 2, false, "late")))
			stream.send(t, eventOut(id, endedEvent(signals.EndClosed)))
		},
	}
	for name, fail := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				sc := newScript(t)
				rec := newRecorder()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				res := openAsync(ctx, sc.client, rec)
				stream := <-sc.conn.streams
				id := stream.recvInput(t).GetSession()
				fail(t, stream, id, cancel)
				require.Error(t, (<-res).err)
				synctest.Wait()
				require.NoError(t, sc.client.Close(t.Context()))
				require.Empty(t, rec.frames, "a sink hears nothing of a session whose open failed")
				require.Empty(t, rec.events, "a sink hears nothing of a session whose open failed")
			})
		})
	}
}

// A plugin that ends its sessions while the host's sinks are slow does not free their places: a session holds its
// place until its sink has had all of it, and Close cancels what the sinks are blocked in and returns when they are
// done.
func TestSessionsThatEndWhileTheirSinkIsBlockedHoldTheirPlaceAndCloseJoinsThem(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sc := newScript(t)
		gate := make(chan struct{}) // never opened: every sink is blocked in Send
		var stream *pipeStream
		recs := make([]*recorder, signalsplugin.MaxStreamSessions)
		for i := range recs {
			rec := newRecorder()
			rec.gate = gate
			recs[i] = rec
			res := openAsync(t.Context(), sc.client, rec)
			if stream == nil {
				stream = <-sc.conn.streams
			}
			id := stream.recvInput(t).GetSession()
			stream.send(t, openedOut(id))
			require.NoError(t, (<-res).err)
			stream.send(t, frameOut(id, scriptFrame(t, 1, true, "x")))
			stream.send(t, eventOut(id, endedEvent(signals.EndCompleted)))
		}
		synctest.Wait()
		res := openAsync(t.Context(), sc.client, newRecorder())
		synctest.Wait()
		select {
		case o := <-res:
			require.Equal(t, codes.ResourceExhausted, status.Code(o.err), "%v", o.err)
		default:
			t.Fatal("an open past the sessions whose sinks are not done was sent to the plugin")
		}
		require.NoError(t, sc.client.Close(t.Context()))
		for _, rec := range recs {
			require.Len(t, rec.events, 1, "Close returned after every sink had its end")
			require.Equal(t, signals.EndCompleted, (<-rec.events).Cause)
			require.Empty(t, rec.frames, "what the sink was blocked in was canceled")
		}
	})
}

// A call that crosses the end of its session is answered after the end, which is a race and not a break of the
// protocol: the call fails, and nothing else.
func TestACallThatCrossesTheEndOfItsSessionFailsAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sc := newScript(t)
		defer sc.client.Close(t.Context())
		stream, a, idA := sc.open(t, newRecorder())
		_, b, idB := sc.answer(t, stream, openAsync(t.Context(), sc.client, newRecorder()), nil)
		updated := make(chan error, 1)
		go func() {
			_, err := a.Update(t.Context(), signals.DefaultSelection())
			updated <- err
		}()
		call := stream.recvInput(t).GetUpdate().GetCall()
		require.NotZero(t, call)
		// The provider ends the session as the call reaches the plugin, which answers the call after the end.
		stream.send(t, eventOut(idA, endedEvent(signals.EndCompleted)))
		require.ErrorIs(t, <-updated, signals.ErrSessionEnded)
		stream.send(t, updateOut(idA, call, codes.NotFound))
		synctest.Wait()
		require.NoError(t, stream.clientCtx.Err(), "the stream and its other sessions go on")
		go func() {
			_, err := b.Update(t.Context(), signals.DefaultSelection())
			updated <- err
		}()
		in := stream.recvInput(t)
		require.Equal(t, idB, in.GetSession())
		stream.send(t, updateOut(idB, in.GetUpdate().GetCall(), codes.OK))
		require.NoError(t, <-updated)
		// An answer to the same call again is not for a call that the host made.
		stream.send(t, updateOut(idA, call, codes.NotFound))
		<-stream.clientCtx.Done()
	})
}

// An open that finds its stream already ended by the plugin fails with the code that the plugin said.
func TestAnOpenThatRacesTheEndOfItsStreamKeepsThePluginsCode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sc := newScript(t)
		defer sc.client.Close(t.Context())
		parked, release := make(chan struct{}), make(chan struct{})
		signalsplugin.SetStreamHook(sc.client, func() {
			close(parked)
			<-release
		})
		res := openAsync(t.Context(), sc.client, newRecorder())
		stream := <-sc.conn.streams
		<-parked
		stream.closeWith(status.Error(codes.Unimplemented, "no stream here"))
		synctest.Wait()
		close(release)
		o := <-res
		require.Equal(t, codes.Unimplemented, status.Code(o.err), "%v", o.err)
		require.Equal(t, signals.FailUnsupported.Sentence(), status.Convert(o.err).Message())
	})
}

// A provider that ends its session as it opens it, before the plugin has said that it is open, has it opened first.
func TestAProviderThatEndsItsSessionAsItOpensItIsOpenedFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, func(ctx context.Context, _ signals.OpenRequest, sink signals.Sink) (signals.Session, error) {
			check(t, sink.Send(ctx, logsFrame(t, sink, true, 0, 1, "x")))
			check(t, sink.Report(ctx, signals.SessionEvent{Kind: signals.SessionEnded, Cause: signals.EndCompleted}))
			return newLiveSession(), nil
		})
		defer r.client.Close(t.Context())
		rec := newRecorder()
		_, err := r.client.Open(t.Context(), logsRequest("prod"), rec)
		require.NoError(t, err, "a session that ends as it opens is opened first")
		require.Equal(t, signals.EndCompleted, rec.ended(t).Cause)
		require.Len(t, rec.frames, 1)
		synctest.Wait()
		require.NoError(t, r.conn.streams[0].clientCtx.Err(), "the stream goes on")
	})
}

// A provider that ends its session from inside a call does not hold up the call, the session or the stream.
func TestAProviderThatEndsItsSessionInsideACallDoesNotHang(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, func(_ context.Context, _ signals.OpenRequest, sink signals.Sink) (signals.Session, error) {
			s := newLiveSession()
			s.update = func(ctx context.Context, _ signals.Selection) (signals.SelectionResult, error) {
				err := sink.Report(ctx, signals.SessionEvent{Kind: signals.SessionEnded, Cause: signals.EndCompleted})
				return signals.SelectionResult{Revision: 1, Limit: 20}, err
			}
			return s, nil
		})
		rec := newRecorder()
		session, err := r.client.Open(t.Context(), logsRequest("prod"), rec)
		require.NoError(t, err)
		_, err = session.Update(t.Context(), signals.DefaultSelection())
		require.ErrorIs(t, err, signals.ErrSessionEnded, "the session ended inside the call")
		require.Equal(t, signals.EndCompleted, rec.ended(t).Cause)
		require.NoError(t, r.client.Close(t.Context()))
		for _, s := range r.conn.streams {
			<-s.handlerDone // Server.Open returned
		}
	})
}

// secretPanic is what a provider panics with: a value that holds the provider's data.
type secretPanic struct{ detail string }

const panicSecret = "token=abc123"

// closePanicker is a session whose Close panics.
type closePanicker struct{ *liveSession }

func (closePanicker) Close(context.Context) error { panic(secretPanic{detail: panicSecret}) }

func recordText(r logging.Record) string {
	var b strings.Builder
	b.WriteString(r.Message)
	for _, f := range r.Fields {
		fmt.Fprintf(&b, " %s=%v", f.Key, f.Value)
	}
	return b.String()
}

func boom() { panic(secretPanic{detail: panicSecret}) }

// panickingOpen is a provider's Open whose code panics where where says: in the first Open, in a call of every session,
// or in the Close of the first session.
func panickingOpen(where string) func(context.Context, signals.OpenRequest, signals.Sink) (signals.Session, error) {
	var opens atomic.Int64
	return func(context.Context, signals.OpenRequest, signals.Sink) (signals.Session, error) {
		first := opens.Add(1) == 1
		s := newLiveSession()
		switch where {
		case "open":
			if first {
				boom()
			}
		case "update":
			s.update = func(context.Context, signals.Selection) (signals.SelectionResult, error) {
				boom()
				return signals.SelectionResult{}, nil
			}
		case "list":
			s.list = func(context.Context, signals.SourcesRequest) (signals.SourcePage, error) {
				boom()
				return signals.SourcePage{}, nil
			}
		case "facets":
			s.facets = func(context.Context, signals.FacetValuesRequest) (signals.FacetValuePage, error) {
				boom()
				return signals.FacetValuePage{}, nil
			}
		case "close":
			if first {
				return closePanicker{s}, nil
			}
		}
		return s, nil
	}
}

// recordLogs makes the default logger record what is logged until the test ends.
func recordLogs(t *testing.T) *logtest.RecordingSink {
	t.Helper()
	records := &logtest.RecordingSink{}
	previous := logging.Default()
	logging.SetDefault(logging.New(logging.Config{
		Name: "test", Level: logging.NewLevelController(logging.LevelTrace), Backend: logging.NewSinkBackend(records),
	}))
	t.Cleanup(func() { logging.SetDefault(previous) })
	return records
}

// requirePanicLogged checks that a panic was logged by its type, and that nothing of its value was.
func requirePanicLogged(t *testing.T, records *logtest.RecordingSink) {
	t.Helper()
	logged := false
	for _, record := range records.Records() {
		require.NotContains(t, recordText(record), panicSecret, "the log holds nothing of the panic's value")
		for _, f := range record.Fields {
			logged = logged || (f.Key == "panic_type" && f.Value != "")
		}
	}
	require.True(t, logged, "the panic is logged by its type")
}

// A panic of provider code fails what panicked, with the code Internal, and the plugin and its other sessions go on.
// The log says the type and the frames of the panic and nothing of its value.
func TestAPanicOfTheProviderFailsWhatPanickedAndNotThePlugin(t *testing.T) {
	type act func(t *testing.T, client *signalsplugin.Client)
	failsInternal := func(t *testing.T, err error) {
		t.Helper()
		require.Equal(t, codes.Internal, status.Code(err), "%v", err)
		require.NotContains(t, err.Error(), panicSecret)
	}
	openOK := func(t *testing.T, client *signalsplugin.Client, rec *recorder) signals.Session {
		t.Helper()
		s, err := client.Open(t.Context(), logsRequest("prod"), rec)
		require.NoError(t, err)
		return s
	}
	cases := map[string]struct {
		where string
		act   act
	}{
		"Open": {"open", func(t *testing.T, client *signalsplugin.Client) {
			_, err := client.Open(t.Context(), logsRequest("prod"), newRecorder())
			failsInternal(t, err)
			openOK(t, client, newRecorder())
		}},
		"Update": {"update", func(t *testing.T, client *signalsplugin.Client) {
			s := openOK(t, client, newRecorder())
			_, err := s.Update(t.Context(), signals.DefaultSelection())
			failsInternal(t, err)
			_, err = s.ListSources(t.Context(), signals.SourcesRequest{Limit: 10})
			require.NoError(t, err, "the session goes on")
		}},
		"ListSources": {"list", func(t *testing.T, client *signalsplugin.Client) {
			s := openOK(t, client, newRecorder())
			_, err := s.ListSources(t.Context(), signals.SourcesRequest{Limit: 10})
			failsInternal(t, err)
			_, err = s.Update(t.Context(), signals.DefaultSelection())
			require.NoError(t, err, "the session goes on")
		}},
		"ListFacetValues": {"facets", func(t *testing.T, client *signalsplugin.Client) {
			s := openOK(t, client, newRecorder())
			_, err := s.ListFacetValues(t.Context(), signals.FacetValuesRequest{Key: "container", Limit: 10})
			failsInternal(t, err)
			_, err = s.Update(t.Context(), signals.DefaultSelection())
			require.NoError(t, err, "the session goes on")
		}},
		"Close": {"close", func(t *testing.T, client *signalsplugin.Client) {
			rec := newRecorder()
			s := openOK(t, client, rec)
			require.NoError(t, s.Close(t.Context()))
			require.Equal(t, signals.EndClosed, rec.ended(t).Cause, "the session ends as if Close had returned")
			openOK(t, client, newRecorder())
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			records := recordLogs(t)
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, panickingOpen(c.where))
				c.act(t, r.client)
				require.NoError(t, r.client.Close(t.Context()))
			})
			requirePanicLogged(t, records)
		})
	}
}

// A server serves a few streams at once: one, and the one that a host opens again while the first ends. A host that
// opens more is refused, so that a broken host does not multiply the sessions of a stream by its streams.
func TestAServerServesAFewStreamsAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, func(context.Context, signals.OpenRequest, signals.Sink) (signals.Session, error) {
			return newLiveSession(), nil
		})
		first, second := rawStream(t, r.conn), rawStream(t, r.conn)
		first.openSession(t, 1, logsRequest("prod"))
		second.openSession(t, 1, logsRequest("prod"))
		third := rawStream(t, r.conn)
		synctest.Wait()
		select {
		case <-third.s.handlerDone:
		default:
			t.Fatal("a third stream at once is served")
		}
		require.Equal(t, codes.ResourceExhausted, status.Code(third.s.handlerErr))
		require.Equal(t, signals.FailTooLarge.Sentence(), status.Convert(third.s.handlerErr).Message())
		first.finish()
		_ = first.ended(t)
		fourth := rawStream(t, r.conn)
		fourth.openSession(t, 1, logsRequest("prod")) // a stream that has ended frees its place
		second.finish()
		fourth.finish()
	})
}
