package signalsplugin_test

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalsplugin "github.com/omniviewdev/plugin-sdk/pkg/signals/plugin"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// scriptConn is a connection to a plugin that is a test: the stream that the client opens is handed to the test, which
// reads what the host sends and sends what it likes, so that the client meets a plugin that breaks the protocol.
type scriptConn struct {
	streams chan *pipeStream
}

func newScriptConn() *scriptConn { return &scriptConn{streams: make(chan *pipeStream, 8)} }

func (c *scriptConn) Invoke(context.Context, string, any, any, ...grpc.CallOption) error {
	return status.Error(codes.Unimplemented, "no unary calls")
}

func (c *scriptConn) NewStream(
	ctx context.Context, _ *grpc.StreamDesc, _ string, _ ...grpc.CallOption,
) (grpc.ClientStream, error) {
	s := newPipeStream(ctx)
	c.streams <- s
	return &clientEnd{s: s}, nil
}

// recvInput reads what the host sent next.
func (s *pipeStream) recvInput(t testing.TB) *signalspb.OpenInput {
	t.Helper()
	select {
	case data := <-s.toServer:
		in := &signalspb.OpenInput{}
		require.NoError(t, proto.Unmarshal(data, in))
		return in
	case <-s.clientCtx.Done():
		t.Fatal("the stream ended before the host sent a message")
		return nil
	}
}

// send sends a message as the plugin.
func (s *pipeStream) send(t testing.TB, out *signalspb.OpenOutput) {
	t.Helper()
	data, err := proto.Marshal(out)
	require.NoError(t, err)
	s.sendRaw(data)
}

func (s *pipeStream) sendRaw(data []byte) {
	select {
	case s.toClient <- data:
	case <-s.clientCtx.Done():
	}
}

// closeWith ends the stream as the plugin: the host's reads return err.
func (s *pipeStream) closeWith(err error) {
	s.handlerErr = err
	s.serverCancel()
	close(s.toClient)
}

// script is a client on a script, with a session that the script opened.
type script struct {
	conn   *scriptConn
	client *signalsplugin.Client
}

func newScript(t testing.TB) *script {
	t.Helper()
	conn := newScriptConn()
	return &script{conn: conn, client: signalsplugin.NewClient(conn)}
}

type opening struct {
	session signals.Session
	err     error
}

// open opens a session through the client, answers it as the plugin does, and returns the stream, the session and the
// number that the host gave it.
func (sc *script) open(t testing.TB, rec *recorder) (*pipeStream, signals.Session, uint64) {
	t.Helper()
	res := make(chan opening, 1)
	go func() {
		s, err := sc.client.Open(t.Context(), logsRequest("prod"), rec)
		res <- opening{s, err}
	}()
	stream := <-sc.conn.streams
	return sc.answer(t, stream, res, rec)
}

func (sc *script) answer(
	t testing.TB, stream *pipeStream, res <-chan opening, _ *recorder,
) (*pipeStream, signals.Session, uint64) {
	t.Helper()
	in := stream.recvInput(t)
	require.NotNil(t, in.GetOpen(), "the host's first message opens the session")
	id := in.GetSession()
	require.NotZero(t, id)
	stream.send(t, &signalspb.OpenOutput{Session: id, Output: &signalspb.OpenOutput_Opened{Opened: &signalspb.Opened{}}})
	o := <-res
	require.NoError(t, o.err)
	return stream, o.session, id
}

// scriptFrame is the stream frame of a session of logs that the plugin sends: the frame numbered seq. The first
// carries the entries of a pod and of its source.
func scriptFrame(t testing.TB, seq uint64, first bool, body string) *signalspb.Frame {
	t.Helper()
	next := signals.Stream{Seq: seq}
	if !first {
		next.FirstSubject, next.FirstSource = 1, 1
	}
	b := signals.NewLogs(signals.LogsSpec{Stream: &next})
	source := uint32(0)
	if first {
		pod, err := b.AddSubject(testPlugin, podSubject("api-1"))
		require.NoError(t, err)
		source, err = b.AddSource("api-1/main", pod, true)
		require.NoError(t, err)
	}
	b.Line(signals.Line{Source: source, Time: testStart + int64(seq), Body: []byte(body + strconv.FormatUint(seq, 10))})
	frame, err := b.Frame()
	require.NoError(t, err)
	return frame.ToProto()
}

func frameOut(session uint64, f *signalspb.Frame) *signalspb.OpenOutput {
	return &signalspb.OpenOutput{Session: session, Output: &signalspb.OpenOutput_Frame{Frame: f}}
}

func eventOut(session uint64, e signals.SessionEvent) *signalspb.OpenOutput {
	return &signalspb.OpenOutput{Session: session, Output: &signalspb.OpenOutput_Event{Event: e.ToProto()}}
}

func endedEvent(cause signals.EndCause) signals.SessionEvent {
	return signals.SessionEvent{Kind: signals.SessionEnded, Cause: cause}
}

// nextInput reads inputs until one of the kind that want says, and returns it. Acks and the like pass.
func nextCloseOf(t testing.TB, s *pipeStream, session uint64) {
	t.Helper()
	for {
		in := s.recvInput(t)
		if in.GetSession() == session && in.GetClose() != nil {
			return
		}
	}
}

const rogueSentence = "the plugin broke the protocol of the signals stream"

func TestAPluginThatIgnoresCreditIsEndedAndItsFramesAreNotBuffered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sc := newScript(t)
		defer sc.client.Close(t.Context())
		rec := newRecorder()
		rec.gate = make(chan struct{}) // the consumer takes nothing, so no frame is acked
		stream, _, id := sc.open(t, rec)
		for seq := uint64(1); seq <= 12; seq++ { // twelve frames of 600 KB, with no credit for more than six
			stream.send(t, frameOut(id, scriptFrame(t, seq, seq == 1, bigBody())))
		}
		nextCloseOf(t, stream, id) // the host tells the plugin to close the session
		close(rec.gate)
		end := rec.ended(t)
		require.Equal(t, signals.EndFailed, end.Cause)
		require.NotContains(t, end.Message, "aaaa", "the sentence holds nothing that the plugin sent")
		require.LessOrEqual(t, len(rec.frames), 7, "what was past the credit was never held")
		// The plugin's own end of the session is the last message that it may send for it.
		stream.send(t, eventOut(id, endedEvent(signals.EndClosed)))
	})
}

func TestAFrameThatBreaksTheSequenceEndsTheSession(t *testing.T) {
	for name, seqs := range map[string][]uint64{"a gap": {1, 3}, "a repeat": {1, 1}, "a start past one": {2}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				sc := newScript(t)
				defer sc.client.Close(t.Context())
				rec := newRecorder()
				stream, _, id := sc.open(t, rec)
				for _, seq := range seqs {
					stream.send(t, frameOut(id, scriptFrame(t, seq, seq == 1 || seqs[0] == 2, "x")))
				}
				nextCloseOf(t, stream, id)
				end := rec.ended(t)
				require.Equal(t, signals.EndFailed, end.Cause)
				reported := signals.SessionEvent{Kind: signals.SessionEnded, Cause: end.Cause, Message: end.Message}
				require.NoError(t, reported.Validate())
			})
		})
	}
}

func TestAFrameThatBreaksTheContractEndsTheSessionWithTheRuleAndNoText(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sc := newScript(t)
		defer sc.client.Close(t.Context())
		rec := newRecorder()
		stream, _, id := sc.open(t, rec)
		// The first frame's entries are not numbered from the session's counter.
		next := signals.Stream{Seq: 1, FirstSubject: 5, FirstSource: 5}
		b := signals.NewLogs(signals.LogsSpec{Stream: &next})
		pod, err := b.AddSubject(testPlugin, podSubject("api-1"))
		require.NoError(t, err)
		src, err := b.AddSource("api-1/main", pod, true)
		require.NoError(t, err)
		b.Line(signals.Line{Source: src, Time: testStart, Body: []byte("HOSTILE-BODY")})
		frame, err := b.Frame()
		require.NoError(t, err)
		stream.send(t, frameOut(id, frame.ToProto()))
		nextCloseOf(t, stream, id)
		end := rec.ended(t)
		require.Equal(t, signals.EndFailed, end.Cause)
		require.NotContains(t, end.Message, "HOSTILE")
		require.NotContains(t, end.Message, "api-1")
	})
}

func TestAFrameAfterTheEndEndsTheStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sc := newScript(t)
		defer sc.client.Close(t.Context())
		first, second := newRecorder(), newRecorder()
		stream, _, id := sc.open(t, first)
		// A second session on the same stream.
		res := make(chan opening, 1)
		go func() {
			s, err := sc.client.Open(t.Context(), logsRequest("prod"), second)
			res <- opening{s, err}
		}()
		in := stream.recvInput(t)
		isOpen := &signalspb.OpenOutput_Opened{Opened: &signalspb.Opened{}}
		stream.send(t, &signalspb.OpenOutput{Session: in.GetSession(), Output: isOpen})
		require.NoError(t, (<-res).err)

		stream.send(t, eventOut(id, endedEvent(signals.EndCompleted)))
		require.Equal(t, signals.EndCompleted, first.ended(t).Cause, "the plugin's own end is delivered")
		stream.send(t, frameOut(id, scriptFrame(t, 1, true, "late")))

		end := second.ended(t)
		require.Equal(t, signals.EndFailed, end.Cause, "the stream ended, and every session with it")
		require.Equal(t, rogueSentence, end.Message)
		<-stream.clientCtx.Done() // The host ends the stream after it has told the sessions.

		// The next session is on a stream of its own.
		go func() {
			s, err := sc.client.Open(t.Context(), logsRequest("prod"), newRecorder())
			res <- opening{s, err}
		}()
		again := <-sc.conn.streams
		require.NotSame(t, stream, again)
		again.recvInput(t)
		again.send(t, &signalspb.OpenOutput{Session: 1, Output: &signalspb.OpenOutput_Opened{Opened: &signalspb.Opened{}}})
		require.NoError(t, (<-res).err)
	})
}

func TestAMessageForASessionThatWasNeverOpenedEndsTheStream(t *testing.T) {
	for name, session := range map[string]uint64{"a session that is zero": 0, "one that was not opened": 99} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				sc := newScript(t)
				defer sc.client.Close(t.Context())
				rec := newRecorder()
				stream, _, _ := sc.open(t, rec)
				stream.send(t, eventOut(session, signals.SessionEvent{Kind: signals.SessionReady}))
				end := rec.ended(t)
				require.Equal(t, signals.EndFailed, end.Cause)
				require.Equal(t, rogueSentence, end.Message)
				<-stream.clientCtx.Done() // The host ends the stream after it has told the sessions.
			})
		})
	}
}

func TestReportsThatTheHostDoesNotTakeAreBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sc := newScript(t)
		defer sc.client.Close(t.Context())
		rec := newRecorder()
		rec.hold = make(chan struct{}) // the consumer takes no report
		stream, _, id := sc.open(t, rec)
		summary := signals.SessionEvent{Kind: signals.SessionSummary, Summary: signals.Summary{Streaming: 1}}
		for range 5000 {
			stream.send(t, eventOut(id, summary))
		}
		nextCloseOf(t, stream, id)
		close(rec.hold)
		require.Equal(t, signals.EndFailed, rec.ended(t).Cause)
		require.LessOrEqual(t, len(rec.events), 2000, "the reports that were held are bounded")
	})
}

func TestACallerThatGivesUpBeforeTheSessionIsOpenClosesIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sc := newScript(t)
		defer sc.client.Close(t.Context())
		ctx, cancel := context.WithCancel(t.Context())
		res := make(chan opening, 1)
		go func() {
			s, err := sc.client.Open(ctx, logsRequest("prod"), newRecorder())
			res <- opening{s, err}
		}()
		stream := <-sc.conn.streams
		id := stream.recvInput(t).GetSession()
		cancel()
		o := <-res
		require.ErrorIs(t, o.err, context.Canceled)
		nextCloseOf(t, stream, id)
		// The plugin answers the open that it had, and then the close: neither is a message after the end.
		stream.send(t, &signalspb.OpenOutput{Session: id, Output: &signalspb.OpenOutput_Opened{Opened: &signalspb.Opened{}}})
		stream.send(t, eventOut(id, endedEvent(signals.EndClosed)))
		synctest.Wait()
		require.NoError(t, stream.clientCtx.Err(), "the stream is as it was")
	})
}

func TestTheStatusOfAPluginIsKeptAsItsCodeAndNoText(t *testing.T) {
	const secret = "token=abc123 /home/u/.kube"
	t.Run("a refused session", func(t *testing.T) {
		for code, want := range map[int32]codes.Code{
			int32(codes.NotFound): codes.NotFound, int32(codes.Unavailable): codes.Unavailable,
			0: codes.Internal, 99: codes.Internal, -4: codes.Internal,
		} {
			synctest.Test(t, func(t *testing.T) {
				sc := newScript(t)
				defer sc.client.Close(t.Context())
				res := make(chan opening, 1)
				go func() {
					s, err := sc.client.Open(t.Context(), logsRequest("prod"), newRecorder())
					res <- opening{s, err}
				}()
				stream := <-sc.conn.streams
				id := stream.recvInput(t).GetSession()
				refused := &signalspb.OpenOutput_Refused{Refused: &signalspb.Failure{Code: code}}
				stream.send(t, &signalspb.OpenOutput{Session: id, Output: refused})
				o := <-res
				require.Equal(t, want, status.Code(o.err))
				require.Equal(t, kindSentence(want), status.Convert(o.err).Message())
			})
		}
	})
	t.Run("a stream that ends with a status", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			sc := newScript(t)
			defer sc.client.Close(t.Context())
			rec := newRecorder()
			stream, _, _ := sc.open(t, rec)
			stream.closeWith(status.Error(codes.Unavailable, secret))
			end := rec.ended(t)
			require.Equal(t, signals.EndConnectionLost, end.Cause)
			require.NotContains(t, end.Message, "abc123")
			res := make(chan opening, 1)
			go func() {
				s, err := sc.client.Open(t.Context(), logsRequest("prod"), newRecorder())
				res <- opening{s, err}
			}()
			again := <-sc.conn.streams
			again.closeWith(status.Error(codes.Unavailable, secret))
			o := <-res
			require.Equal(t, codes.Unavailable, status.Code(o.err))
			require.NotContains(t, o.err.Error(), "abc123")
		})
	})
}

func kindSentence(code codes.Code) string {
	for _, kind := range signals.ProviderErrorKinds() {
		if kind.Sentence() != "" && codeOfKind(kind) == code {
			return kind.Sentence()
		}
	}
	return signals.FailInternal.Sentence()
}

func codeOfKind(kind signals.ProviderErrorKind) codes.Code {
	switch kind {
	case signals.FailUnsupported:
		return codes.Unimplemented
	case signals.FailNotFound:
		return codes.NotFound
	case signals.FailInvalid:
		return codes.InvalidArgument
	case signals.FailUnavailable:
		return codes.Unavailable
	case signals.FailDeadline:
		return codes.DeadlineExceeded
	case signals.FailTooLarge:
		return codes.ResourceExhausted
	case signals.FailCanceled:
		return codes.Canceled
	case signals.FailDenied:
		return codes.PermissionDenied
	case signals.FailInternal:
		return codes.Internal
	}
	return codes.Internal
}

func TestTheClientAcksAFrameWhenTheConsumerHasTakenIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sc := newScript(t)
		defer sc.client.Close(t.Context())
		rec := newRecorder()
		rec.gate = make(chan struct{})
		stream, _, id := sc.open(t, rec)
		stream.send(t, frameOut(id, scriptFrame(t, 1, true, "x")))
		synctest.Wait()
		select {
		case in := <-stream.toServer:
			t.Fatalf("the host sent %v before the consumer took the frame", in)
		default:
		}
		close(rec.gate)
		in := stream.recvInput(t)
		require.Equal(t, id, in.GetSession())
		require.Equal(t, uint64(1), in.GetAck().GetSeq())
	})
}

func TestAnAnswerForACallThatWasNeverMadeEndsTheSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sc := newScript(t)
		defer sc.client.Close(t.Context())
		rec := newRecorder()
		stream, _, id := sc.open(t, rec)
		stray := &signalspb.OpenOutput_Update{Update: &signalspb.UpdateOutput{
			Call: 7, Result: &signalspb.UpdateOutput_Applied{Applied: &signalspb.SelectionResult{Limit: 5}},
		}}
		stream.send(t, &signalspb.OpenOutput{Session: id, Output: stray})
		nextCloseOf(t, stream, id)
		require.Equal(t, signals.EndFailed, rec.ended(t).Cause)
	})
}

func TestAMessageWithNothingInItIsIgnored(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sc := newScript(t)
		defer sc.client.Close(t.Context())
		rec := newRecorder()
		stream, _, id := sc.open(t, rec)
		stream.send(t, &signalspb.OpenOutput{Session: id})
		stream.send(t, frameOut(id, scriptFrame(t, 1, true, "x")))
		require.Equal(t, uint64(1), *(<-rec.frames).Meta.Seq)
	})
}

// callAnswersAreRoutedByNumber: two calls in flight are answered in the other order.
func TestTwoCallsInFlightAreAnsweredByTheirNumbers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sc := newScript(t)
		defer sc.client.Close(t.Context())
		stream, session, id := sc.open(t, newRecorder())
		var wg sync.WaitGroup
		results := make([]signals.SelectionResult, 2)
		for i := range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r, err := session.Update(t.Context(), signals.Selection{Limit: i + 1})
				check(t, err)
				results[i] = r
			}()
		}
		calls := map[int64]uint64{}
		for range 2 {
			in := stream.recvInput(t)
			calls[in.GetUpdate().GetSelection().GetLimit()] = in.GetUpdate().GetCall()
		}
		for _, limit := range []int64{2, 1} { // the second is answered first
			applied := &signalspb.SelectionResult{Revision: uint64(limit), Limit: limit}
			answer := &signalspb.OpenOutput_Update{Update: &signalspb.UpdateOutput{
				Call: calls[limit], Result: &signalspb.UpdateOutput_Applied{Applied: applied},
			}}
			stream.send(t, &signalspb.OpenOutput{Session: id, Output: answer})
		}
		wg.Wait()
		require.Equal(t, signals.SelectionResult{Revision: 1, Limit: 1}, results[0])
		require.Equal(t, signals.SelectionResult{Revision: 2, Limit: 2}, results[1])
	})
}
