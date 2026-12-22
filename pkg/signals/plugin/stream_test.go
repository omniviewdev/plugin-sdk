package signalsplugin_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalsplugin "github.com/omniviewdev/plugin-sdk/pkg/signals/plugin"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// check fails the test from a goroutine that the test does not run on.
func check(t testing.TB, err error) {
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

// sender runs the provider's one sender: it builds and sends n frames of a session, and returns when it is done.
func sender(ctx context.Context, t testing.TB, sink signals.Sink, frames, lines int, body string) {
	for i := range frames {
		if err := sink.Send(ctx, logsFrame(t, sink, i == 0, 0, lines, body)); err != nil {
			return
		}
	}
}

func TestFramesOfASessionHaveRisingSeq(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, func(ctx context.Context, _ signals.OpenRequest, sink signals.Sink) (signals.Session, error) {
			go sender(ctx, t, sink, 3, 2, "x")
			return newLiveSession(), nil
		})
		defer r.client.Close(t.Context())
		rec := newRecorder()
		session, err := r.client.Open(t.Context(), logsRequest("prod"), rec)
		require.NoError(t, err)
		for want := uint64(1); want <= 3; want++ {
			f := <-rec.frames
			require.Equal(t, want, *f.Meta.Seq)
		}
		require.NoError(t, session.Close(t.Context()))
		require.Equal(t, signals.EndClosed, rec.ended(t).Cause)
	})
}

func TestATableEntryIsSentOnceInTheFrameOfItsFirstUse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, func(ctx context.Context, _ signals.OpenRequest, sink signals.Sink) (signals.Session, error) {
			go sender(ctx, t, sink, 3, 2, "x")
			return newLiveSession(), nil
		})
		defer r.client.Close(t.Context())
		rec := newRecorder()
		session, err := r.client.Open(t.Context(), logsRequest("prod"), rec)
		require.NoError(t, err)
		first := <-rec.frames
		require.Len(t, first.Meta.Subjects, 1)
		require.Len(t, first.Meta.Sources, 1)
		for range 2 {
			later := <-rec.frames
			require.Empty(t, later.Meta.Subjects, "an entry that the session holds is never sent again")
			require.Empty(t, later.Meta.Sources)
			require.Equal(t, first.Meta.Sources[0].N, later.Fields[3].Refs[0], "its rows name it by its number")
		}
		require.NoError(t, session.Close(t.Context()))
	})
}

// A frame that does not carry the numbers that the session is at is refused by the sink, and nothing of it is sent.
func TestASinkRefusesAFrameThatDoesNotFollowTheSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		refused := make(chan error, 3)
		r := newRig(t, func(ctx context.Context, _ signals.OpenRequest, sink signals.Sink) (signals.Session, error) {
			go func() {
				first := logsFrame(t, sink, true, 0, 1, "a")
				check(t, sink.Send(ctx, first))
				// The same numbers again: a repeat of the frame that was sent.
				refused <- sink.Send(ctx, first)
				// A frame whose entries start where an earlier one did.
				stale := sink.Next()
				stale.FirstSubject = 0
				b := signals.NewLogs(signals.LogsSpec{Stream: &stale})
				pod, err := b.AddSubject(testPlugin, podSubject("api-2"))
				check(t, err)
				src, err := b.AddSource("api-2/main", pod, true)
				check(t, err)
				b.Line(signals.Line{Source: src, Time: testStart, Body: []byte("x")})
				frame, err := b.Frame()
				check(t, err)
				refused <- sink.Send(ctx, frame)
				// The frame that does follow is sent.
				refused <- sink.Send(ctx, logsFrame(t, sink, false, 0, 1, "b"))
			}()
			return newLiveSession(), nil
		})
		defer r.client.Close(t.Context())
		rec := newRecorder()
		session, err := r.client.Open(t.Context(), logsRequest("prod"), rec)
		require.NoError(t, err)
		requireRule(t, <-refused, signals.RuleStream)
		requireRule(t, <-refused, signals.RuleStream)
		require.NoError(t, <-refused)
		require.Equal(t, []string{"a0"}, bodies(t, <-rec.frames))
		require.Equal(t, []string{"b0"}, bodies(t, <-rec.frames))
		require.NoError(t, session.Close(t.Context()))
	})
}

// bigBody makes frames that are most of a megabyte, so that a few of them fill the credit of a session.
func bigBody() string { return strings.Repeat("a", 600_000) }

func TestASessionWithNoCreditSendsNothingAndLosesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const total = 12
		var sentCount atomic.Int64
		var wire atomic.Int64
		done := make(chan struct{})
		r := newRig(t, func(ctx context.Context, _ signals.OpenRequest, sink signals.Sink) (signals.Session, error) {
			go func() {
				defer close(done)
				for i := range total {
					frame := logsFrame(t, sink, i == 0, 0, 1, bigBody())
					if err := sink.Send(ctx, frame); err != nil {
						return
					}
					wire.Add(int64(proto.Size(frame.ToProto())))
					sentCount.Add(1)
				}
			}()
			return newLiveSession(), nil
		})
		defer r.client.Close(t.Context())
		rec := newRecorder()
		rec.gate = make(chan struct{}) // the consumer takes nothing, so the host acks nothing
		session, err := r.client.Open(t.Context(), logsRequest("prod"), rec)
		require.NoError(t, err)

		synctest.Wait()
		stalled := sentCount.Load()
		require.Positive(t, stalled)
		require.Less(t, stalled, int64(total), "the provider's Send waits for credit")
		require.LessOrEqual(t, wire.Load(), int64(signals.FlowBudgetBytes), "no more than the credit is out")
		synctest.Wait()
		require.Equal(t, stalled, sentCount.Load(), "and it sends nothing more while there is none")

		close(rec.gate) // the consumer takes frames, and the acks release the credit
		for i := range total {
			f := <-rec.frames
			require.Equal(t, uint64(i+1), *f.Meta.Seq, "in order, none missing")
		}
		<-done
		require.NoError(t, session.Close(t.Context()))
	})
}

func TestAnAckBeyondWhatWasSentIsClamped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var sentCount atomic.Int64
		r := newRig(t, func(ctx context.Context, _ signals.OpenRequest, sink signals.Sink) (signals.Session, error) {
			go func() {
				for i := range 24 {
					if sink.Send(ctx, logsFrame(t, sink, i == 0, 0, 1, bigBody())) != nil {
						return
					}
					sentCount.Add(1)
				}
			}()
			return newLiveSession(), nil
		})
		stream := rawStream(t, r.conn)
		stream.openSession(t, 1, logsRequest("prod"))
		synctest.Wait()
		window := sentCount.Load()
		require.Positive(t, window)
		require.Less(t, window, int64(12), "the provider waits for credit, about six frames of it")

		// An ack that names a frame that was never sent is the ack of what was sent: it frees the window and no more.
		stream.ack(t, 1, 1<<60)
		synctest.Wait()
		require.Equal(t, 2*window, sentCount.Load(), "it released what was sent, and the next window is out")

		// And it did not make every later ack look like a repeat: this one frees the second window.
		stream.ack(t, 1, uint64(2*window))
		synctest.Wait()
		require.Equal(t, 3*window, sentCount.Load())
		stream.finish()
	})
}

func TestClosingOneSessionLeavesTheOthers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var sessions []*liveSession
		r := newRig(t, func(ctx context.Context, req signals.OpenRequest, sink signals.Sink) (signals.Session, error) {
			s := newLiveSession()
			mu.Lock()
			sessions = append(sessions, s)
			mu.Unlock()
			go func() {
				for i := 0; ; i++ {
					if sink.Send(ctx, logsFrame(t, sink, i == 0, 0, 1, req.Connection)) != nil {
						return
					}
				}
			}()
			return s, nil
		})
		defer r.client.Close(t.Context())
		a, b := newRecorder(), newRecorder()
		sessionA, err := r.client.Open(t.Context(), logsRequest("prod"), a)
		require.NoError(t, err)
		_, err = r.client.Open(t.Context(), logsRequest("prod"), b)
		require.NoError(t, err)
		<-a.frames
		<-b.frames
		require.NoError(t, sessionA.Close(t.Context()))
		require.Equal(t, signals.EndClosed, a.ended(t).Cause)
		mu.Lock()
		closed := 0
		for _, s := range sessions {
			select {
			case <-s.closed:
				closed++
			default:
			}
		}
		mu.Unlock()
		require.Equal(t, 1, closed, "the provider closed the one session")
		// The other goes on.
		before := len(b.frames)
		for range 3 {
			<-b.frames
		}
		require.GreaterOrEqual(t, len(b.frames)+3, before)
		_, err = sessionA.Update(t.Context(), signals.DefaultSelection())
		require.ErrorIs(t, err, signals.ErrSessionEnded)
	})
}

// Close joins what it started: when it returns, every sink has had its end. The bubble proves the rest: synctest.Test
// fails a test that leaves a goroutine blocked in it.
func TestTheHostCancellingTheStreamEndsEverySessionAndLeavesNoGoroutine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var canceled atomic.Int64
		r := newRig(t, func(ctx context.Context, _ signals.OpenRequest, sink signals.Sink) (signals.Session, error) {
			go func() {
				defer canceled.Add(1)
				for i := 0; ; i++ {
					if sink.Send(ctx, logsFrame(t, sink, i == 0, 0, 1, "x")) != nil {
						return
					}
				}
			}()
			return newLiveSession(), nil
		})
		recs := []*recorder{newRecorder(), newRecorder(), newRecorder()}
		for _, rec := range recs {
			_, err := r.client.Open(t.Context(), logsRequest("prod"), rec)
			require.NoError(t, err)
		}
		require.NoError(t, r.client.Close(t.Context()))
		for _, rec := range recs {
			require.Len(t, rec.events, 1, "Close returned after the sink had its end")
			require.Equal(t, signals.EndConnectionLost, (<-rec.events).Cause)
		}
		for _, s := range r.conn.streams {
			<-s.handlerDone // the plugin's handler returned, which it does after every goroutine of the stream
		}
		synctest.Wait()
		require.Equal(t, int64(len(recs)), canceled.Load(), "every provider's sender returned")
	})
}

func TestAnUpdateReachesTheSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var got signals.Selection
		r := newRig(t, func(context.Context, signals.OpenRequest, signals.Sink) (signals.Session, error) {
			s := newLiveSession()
			s.update = func(_ context.Context, sel signals.Selection) (signals.SelectionResult, error) {
				got = sel
				return signals.SelectionResult{Revision: 7, Limit: 33}, nil
			}
			return s, nil
		})
		defer r.client.Close(t.Context())
		session, err := r.client.Open(t.Context(), logsRequest("prod"), newRecorder())
		require.NoError(t, err)
		where := []signals.DimensionFilter{{Key: "container", Values: []string{"main"}}}
		want := signals.Selection{
			Include: []string{"api-1/main"}, Limit: 33, Rules: []signals.SourceRule{{Text: "main", Where: where}},
		}
		result, err := session.Update(t.Context(), want)
		require.NoError(t, err)
		require.Equal(t, signals.SelectionResult{Revision: 7, Limit: 33}, result)
		require.Equal(t, want, got)
	})
}

func TestListSourcesAndFacetsAreAnsweredOnTheStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		total := 2
		page := signals.SourcePage{
			Sources: []signals.SourceInfo{{ID: "api-1/main", State: signals.StateStreaming, Label: "main"}},
			Next:    "cursor-1", Revision: 3, Total: &total,
			Facets: []signals.Facet{{Key: "container", Values: []signals.FacetValue{{Value: "main"}}}},
		}
		values := signals.FacetValuePage{Values: []signals.FacetValue{{Value: "sidecar"}}, Next: "v-2"}
		r := newRig(t, func(context.Context, signals.OpenRequest, signals.Sink) (signals.Session, error) {
			s := newLiveSession()
			s.list = func(_ context.Context, in signals.SourcesRequest) (signals.SourcePage, error) {
				require.Equal(t, "ma", in.Text)
				return page, nil
			}
			s.facets = func(_ context.Context, in signals.FacetValuesRequest) (signals.FacetValuePage, error) {
				require.Equal(t, "container", in.Key)
				return values, nil
			}
			return s, nil
		})
		defer r.client.Close(t.Context())
		session, err := r.client.Open(t.Context(), logsRequest("prod"), newRecorder())
		require.NoError(t, err)
		gotPage, err := session.ListSources(t.Context(), signals.SourcesRequest{Text: "ma", Limit: 10})
		require.NoError(t, err)
		require.Equal(t, page, gotPage)
		gotValues, err := session.ListFacetValues(t.Context(), signals.FacetValuesRequest{Key: "container", Limit: 10})
		require.NoError(t, err)
		require.Equal(t, values, gotValues)
	})
}

func TestACallThatTheProviderFailsKeepsItsCodeAndNoText(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		secret := errors.New("token=abc123 /home/u/.kube")
		r := newRig(t, func(context.Context, signals.OpenRequest, signals.Sink) (signals.Session, error) {
			s := newLiveSession()
			s.update = func(context.Context, signals.Selection) (signals.SelectionResult, error) {
				return signals.SelectionResult{}, signals.Unavailable(secret)
			}
			s.list = func(context.Context, signals.SourcesRequest) (signals.SourcePage, error) {
				return signals.SourcePage{}, secret // not typed
			}
			s.facets = func(context.Context, signals.FacetValuesRequest) (signals.FacetValuePage, error) {
				// An answer that breaks the contract is the provider's failure.
				return signals.FacetValuePage{Values: []signals.FacetValue{{Value: "a\nb"}}}, nil
			}
			return s, nil
		})
		defer r.client.Close(t.Context())
		session, err := r.client.Open(t.Context(), logsRequest("prod"), newRecorder())
		require.NoError(t, err)
		_, err = session.Update(t.Context(), signals.DefaultSelection())
		require.Equal(t, codes.Unavailable, status.Code(err))
		require.Equal(t, signals.FailUnavailable.Sentence(), status.Convert(err).Message())
		_, err = session.ListSources(t.Context(), signals.SourcesRequest{})
		require.Equal(t, codes.Internal, status.Code(err))
		require.NotContains(t, err.Error(), "abc123")
		_, err = session.ListFacetValues(t.Context(), signals.FacetValuesRequest{Key: "k"})
		require.Equal(t, codes.Internal, status.Code(err))
	})
}

func TestAProviderThatFailsToOpenEndsThatSessionOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		secret := errors.New("token=abc123")
		r := newRig(t, func(ctx context.Context, req signals.OpenRequest, sink signals.Sink) (signals.Session, error) {
			if req.Signals[0] == "bad" {
				return nil, signals.NotFound(secret)
			}
			go sender(ctx, t, sink, 1<<30, 1, "x")
			return newLiveSession(), nil
		})
		defer r.client.Close(t.Context())
		good, bad := newRecorder(), newRecorder()
		_, err := r.client.Open(t.Context(), logsRequest("prod"), good)
		require.NoError(t, err)
		badRequest := logsRequest("prod")
		badRequest.Signals = []string{"bad"}
		_, err = r.client.Open(t.Context(), badRequest, bad)
		require.Equal(t, codes.NotFound, status.Code(err))
		require.Equal(t, signals.FailNotFound.Sentence(), status.Convert(err).Message())
		<-good.frames
		<-good.frames
	})
}

func TestAProviderWithoutAStreamIsUnsupportedThroughTheClient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conn := &pipeConn{server: signalsplugin.NewServer(neverCalled(t))} // a provider that is not a Streamer
		client := signalsplugin.NewClient(conn)
		defer client.Close(t.Context())
		_, err := client.Open(t.Context(), logsRequest("prod"), newRecorder())
		require.Equal(t, codes.Unimplemented, status.Code(err), "the host reads that as unsupported: %v", err)
		require.Equal(t, signals.FailUnsupported.Sentence(), status.Convert(err).Message())
	})
}

func TestARefusedOpenRunsNoProviderCode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, nil) // a provider whose Open fails the test when it runs
		stream := rawStream(t, r.conn)
		request := logsRequest("other") // the connection is not the one that the origin is reached through
		stream.sendInput(t, &signalspb.OpenInput{Session: 1, Input: &signalspb.OpenInput_Open{Open: request.ToProto()}})
		out := stream.expect(t)
		require.Equal(t, uint64(1), out.GetSession())
		require.Equal(t, int32(codes.InvalidArgument), out.GetRefused().GetCode())
		// The stream is not touched: the next session is read.
		stream.sendInput(t, &signalspb.OpenInput{Session: 2, Input: &signalspb.OpenInput_Open{Open: request.ToProto()}})
		require.Equal(t, uint64(2), stream.expect(t).GetSession())
		stream.finish()
	})
}
