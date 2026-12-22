package signalsplugin_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

func seedInputs(t testing.TB) [][]byte {
	t.Helper()
	open := marshalInput(t, openInput(2, logsRequest("prod")))
	return [][]byte{
		open,
		open[:len(open)/2],
		marshalInput(t, &signalspb.OpenInput{Session: 1, Input: &signalspb.OpenInput_Ack{Ack: &signalspb.Ack{Seq: 1 << 40}}}),
		marshalInput(t, &signalspb.OpenInput{Session: 1, Input: &signalspb.OpenInput_Close{Close: &signalspb.Close{}}}),
		marshalInput(t, &signalspb.OpenInput{Session: 1, Input: &signalspb.OpenInput_Update{
			Update: &signalspb.UpdateInput{Call: 1, Selection: &signalspb.Selection{Limit: 1 << 40}},
		}}),
		protowire.AppendString(protowire.AppendTag(open, 99, protowire.BytesType), "x"),
		{0xff, 0xff, 0xff, 0xff},
		{},
	}
}

// FuzzStreamHostInput feeds any bytes to the plugin's end of the stream as the host's next message, after a session was
// opened. Whatever it is, nothing panics, provider code runs only for an open request that is valid, and the stream
// ends when the host does, with no session left running.
func FuzzStreamHostInput(f *testing.F) {
	for _, seed := range seedInputs(f) {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		sessions := make(chan context.Context, 4)
		r := newRig(t, func(ctx context.Context, request signals.OpenRequest, _ signals.Sink) (signals.Session, error) {
			if err := request.Validate(); err != nil {
				t.Errorf("provider code ran for a request that is not valid: %v", err)
			}
			sessions <- ctx
			return newLiveSession(), nil
		})
		h := rawStream(t, r.conn)
		h.openSession(t, 1, logsRequest("prod"))
		first := <-sessions
		h.rawSend(t, data)
		h.finish()
		<-h.s.handlerDone
		<-first.Done() // every session ended with the stream
	})
}

// FuzzStreamPluginOutput feeds any bytes to the host's end of the stream as the plugin's next message, after a session
// was opened. Whatever it is, nothing panics, the consumer is handed frames in the order of their sequence numbers
// and only that, and the session ends with exactly one end report.
func FuzzStreamPluginOutput(f *testing.F) {
	frame := func(seq uint64, first bool) []byte {
		data, err := protoMarshal(frameOut(1, scriptFrame(f, seq, first, "x")))
		require.NoError(f, err)
		return data
	}
	for _, seed := range [][]byte{
		frame(1, true), frame(2, false), frame(1, false), {0xff, 0xff}, {},
		mustMarshal(f, eventOut(1, signals.SessionEvent{Kind: signals.SessionReady})),
		mustMarshal(f, eventOut(1, endedEvent(signals.EndCompleted))),
		mustMarshal(f, eventOut(2, signals.SessionEvent{Kind: signals.SessionReady})),
		mustMarshal(f, &signalspb.OpenOutput{Session: 1, Output: &signalspb.OpenOutput_Opened{Opened: &signalspb.Opened{}}}),
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		sc := newScript(t)
		rec := newRecorder()
		stream, _, _ := sc.open(t, rec)
		stream.sendRaw(data)
		stream.send(t, frameOut(1, scriptFrame(t, 1, true, "y")))
		require.NoError(t, sc.client.Close(t.Context()))
		ended := 0
		for e := range rec.events {
			if e.Kind == signals.SessionEnded {
				ended++
				break
			}
		}
		require.Equal(t, 1, ended)
		last := uint64(0)
		for len(rec.frames) > 0 {
			seq := *(<-rec.frames).Meta.Seq
			require.Equal(t, last+1, seq)
			last = seq
		}
	})
}
