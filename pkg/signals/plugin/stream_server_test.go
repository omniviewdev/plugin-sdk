package signalsplugin_test

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// ended waits for the handler of the stream to return, and returns what it said.
func (h *rawHost) ended(t testing.TB) error {
	t.Helper()
	<-h.s.handlerDone
	return h.s.handlerErr
}

func openInput(session uint64, request signals.OpenRequest) *signalspb.OpenInput {
	return &signalspb.OpenInput{Session: session, Input: &signalspb.OpenInput_Open{Open: request.ToProto()}}
}

// A host that breaks the protocol ends the stream, and nothing that it sent runs provider code or comes back in the
// sentence. The sessions that were open end with it.
func TestAHostThatBreaksTheProtocolEndsTheStreamWithAValueFreeSentence(t *testing.T) {
	const hostile = "HOSTILE-SENTINEL"
	cases := map[string]func(*rawHost, *testing.T){
		"a field that this version does not know": func(h *rawHost, t *testing.T) {
			data := marshalInput(t, openInput(2, logsRequest("prod")))
			h.rawSend(t, protowire.AppendString(protowire.AppendTag(data, 99, protowire.BytesType), hostile))
		},
		"a session of zero": func(h *rawHost, t *testing.T) {
			h.sendInput(t, openInput(0, logsRequest("prod")))
		},
		"a session number that is used again": func(h *rawHost, t *testing.T) {
			h.sendInput(t, openInput(1, logsRequest("prod")))
		},
		"an ack for a session that was never opened": func(h *rawHost, t *testing.T) {
			h.ack(t, 50, 1)
		},
		"a close for a session that was never opened": func(h *rawHost, t *testing.T) {
			h.sendInput(t, &signalspb.OpenInput{Session: 50, Input: &signalspb.OpenInput_Close{Close: &signalspb.Close{}}})
		},
		"a call whose number is zero": func(h *rawHost, t *testing.T) {
			h.sendInput(t, &signalspb.OpenInput{Session: 1, Input: &signalspb.OpenInput_Update{
				Update: &signalspb.UpdateInput{Selection: &signalspb.Selection{}},
			}})
		},
		"a message that holds nothing": func(h *rawHost, t *testing.T) {
			h.sendInput(t, &signalspb.OpenInput{Session: 1})
		},
		"a message that is cut short": func(h *rawHost, t *testing.T) {
			h.rawSend(t, marshalInput(t, openInput(2, logsRequest("prod")))[:12])
		},
	}
	for name, misbehave := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var opened atomic.Int64
				sessionCtx := make(chan context.Context, 1)
				r := newRig(t, func(ctx context.Context, _ signals.OpenRequest, _ signals.Sink) (signals.Session, error) {
					if opened.Add(1) > 1 {
						t.Errorf("provider code ran for a message that breaks the protocol")
					}
					sessionCtx <- ctx
					return newLiveSession(), nil
				})
				h := rawStream(t, r.conn)
				h.openSession(t, 1, logsRequest("prod"))
				ctx := <-sessionCtx
				misbehave(h, t)
				err := h.ended(t)
				require.Equal(t, codes.InvalidArgument, status.Code(err), "%v", err)
				require.NotContains(t, status.Convert(err).Message(), hostile)
				<-ctx.Done() // the session that was open ended with the stream
				synctest.Wait()
			})
		})
	}
}

// A message for a session that has ended is a race that a correct host loses, and is not a break of the protocol.
func TestAMessageForASessionThatHasEndedIsIgnored(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, func(context.Context, signals.OpenRequest, signals.Sink) (signals.Session, error) {
			return newLiveSession(), nil
		})
		h := rawStream(t, r.conn)
		h.openSession(t, 1, logsRequest("prod"))
		h.sendInput(t, &signalspb.OpenInput{Session: 1, Input: &signalspb.OpenInput_Close{Close: &signalspb.Close{}}})
		for {
			out := h.expect(t)
			if e := out.GetEvent(); e != nil {
				require.Equal(t, signalspb.SessionEventKind_SESSION_EVENT_KIND_ENDED, e.GetKind())
				break
			}
		}
		h.ack(t, 1, 3)
		h.sendInput(t, &signalspb.OpenInput{Session: 1, Input: &signalspb.OpenInput_Close{Close: &signalspb.Close{}}})
		h.sendInput(t, &signalspb.OpenInput{Session: 1, Input: &signalspb.OpenInput_Update{
			Update: &signalspb.UpdateInput{Call: 4, Selection: &signalspb.Selection{}},
		}})
		out := h.expect(t)
		require.Equal(t, uint64(4), out.GetUpdate().GetCall(), "a call to an ended session is answered, with a failure")
		require.NotNil(t, out.GetUpdate().GetFailed())
		h.sendInput(t, openInput(2, logsRequest("prod")))
		require.Equal(t, uint64(2), h.expect(t).GetSession(), "and the stream goes on")
		h.finish()
	})
}

func TestAHostThatNeverGrantsCreditHoldsBoundedPluginMemory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var sent, wire atomic.Int64
		r := newRig(t, func(ctx context.Context, _ signals.OpenRequest, sink signals.Sink) (signals.Session, error) {
			go func() {
				for i := range 200 {
					frame := logsFrame(t, sink, i == 0, 0, 1, bigBody())
					if sink.Send(ctx, frame) != nil {
						return
					}
					wire.Add(int64(proto.Size(frame.ToProto())))
					sent.Add(1)
				}
			}()
			return newLiveSession(), nil
		})
		h := rawStream(t, r.conn)
		h.openSession(t, 1, logsRequest("prod")) // and then the host reads, and never acks
		synctest.Wait()
		require.Positive(t, sent.Load())
		require.Less(t, sent.Load(), int64(200))
		require.LessOrEqual(t, wire.Load(), int64(signals.FlowBudgetBytes))
		require.Len(t, h.out, int(sent.Load()), "what the plugin sent is all that is out: nothing is held in it")
		h.finish()
	})
}

func TestASessionsInFlightCallsAndTheSessionsOfAStreamAreBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		r := newRig(t, func(context.Context, signals.OpenRequest, signals.Sink) (signals.Session, error) {
			s := newLiveSession()
			s.update = func(ctx context.Context, _ signals.Selection) (signals.SelectionResult, error) {
				select {
				case <-release:
					return signals.SelectionResult{Revision: 1, Limit: 1}, nil
				case <-ctx.Done():
					return signals.SelectionResult{}, ctx.Err()
				}
			}
			return s, nil
		})
		h := rawStream(t, r.conn)
		h.openSession(t, 1, logsRequest("prod"))
		for call := uint64(1); call <= 9; call++ {
			h.sendInput(t, &signalspb.OpenInput{Session: 1, Input: &signalspb.OpenInput_Update{
				Update: &signalspb.UpdateInput{Call: call, Selection: &signalspb.Selection{Limit: 1}},
			}})
		}
		out := h.expect(t) // the only answer while the eight calls are held is the refusal of the ninth
		require.Equal(t, uint64(9), out.GetUpdate().GetCall())
		require.Equal(t, int32(codes.ResourceExhausted), out.GetUpdate().GetFailed().GetCode())
		close(release)

		for id := uint64(2); id <= 300; id++ {
			h.sendInput(t, openInput(id, logsRequest("prod")))
		}
		refused := 0
		for len(h.out) > 0 || refused == 0 {
			o := h.expect(t)
			if o.GetRefused() != nil {
				refused++
				require.Equal(t, int32(codes.ResourceExhausted), o.GetRefused().GetCode())
			}
			synctest.Wait()
		}
		require.Positive(t, refused, "past the sessions of a stream, a session is refused and the others are not touched")
		h.finish()
	})
}

func TestACallIsAnsweredBeforeTheSessionEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		held := make(chan struct{})
		r := newRig(t, func(context.Context, signals.OpenRequest, signals.Sink) (signals.Session, error) {
			s := newLiveSession()
			s.update = func(ctx context.Context, _ signals.Selection) (signals.SelectionResult, error) {
				close(held)
				<-ctx.Done()
				return signals.SelectionResult{}, ctx.Err()
			}
			return s, nil
		})
		h := rawStream(t, r.conn)
		h.openSession(t, 1, logsRequest("prod"))
		h.sendInput(t, &signalspb.OpenInput{Session: 1, Input: &signalspb.OpenInput_Update{
			Update: &signalspb.UpdateInput{Call: 1, Selection: &signalspb.Selection{Limit: 1}},
		}})
		<-held
		h.sendInput(t, &signalspb.OpenInput{Session: 1, Input: &signalspb.OpenInput_Close{Close: &signalspb.Close{}}})
		first := h.expect(t)
		require.Equal(t, uint64(1), first.GetUpdate().GetCall(), "the answer to a call comes before the end of its session")
		last := h.expect(t)
		require.Equal(t, signalspb.SessionEventKind_SESSION_EVENT_KIND_ENDED, last.GetEvent().GetKind())
		require.Equal(t, signalspb.EndCause_END_CAUSE_CLOSED, last.GetEvent().GetCause())
		h.finish()
	})
}

// A provider that ends its own session reports it, and the transport lets it: nothing is sent after, and the provider's
// sink says so.
func TestAProviderThatEndsItsSessionIsHeldToIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		after := make(chan [2]error, 1)
		r := newRig(t, func(ctx context.Context, _ signals.OpenRequest, sink signals.Sink) (signals.Session, error) {
			go func() {
				check(t, sink.Send(ctx, logsFrame(t, sink, true, 0, 1, "x")))
				check(t, sink.Report(ctx, signals.SessionEvent{Kind: signals.SessionEnded, Cause: signals.EndCompleted}))
				after <- [2]error{
					sink.Send(ctx, logsFrame(t, sink, false, 0, 1, "y")),
					sink.Report(ctx, signals.SessionEvent{Kind: signals.SessionReady}),
				}
			}()
			return newLiveSession(), nil
		})
		defer r.client.Close(t.Context())
		rec := newRecorder()
		_, err := r.client.Open(t.Context(), logsRequest("prod"), rec)
		require.NoError(t, err)
		require.Equal(t, signals.EndCompleted, rec.ended(t).Cause)
		errs := <-after
		require.ErrorIs(t, errs[0], signals.ErrSessionEnded)
		require.ErrorIs(t, errs[1], signals.ErrSessionEnded)
		require.Len(t, rec.frames, 1)
	})
}
