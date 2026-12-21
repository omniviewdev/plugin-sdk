package signalsplugin

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

func requestBytes(t testing.TB) []byte {
	t.Helper()
	incarnation := "uid-1"
	request := signals.QueryRequest{
		Connection: "prod",
		Subjects: []signals.QuerySubject{{PluginID: "kubernetes", Subject: resourcev2.Subject{
			Route: resourcev2.AccessRoute{Connection: "prod"},
			Reference: &resourcev2.ResourceReference{
				Address:     resourcev2.ResourceAddress{Provider: "kubernetes", Authority: "a", Type: "core/v1/Pod", ID: "api-1"},
				Incarnation: &incarnation,
			},
		}}},
		Signals:  []string{"cpu_usage"},
		Window:   signals.ReadWindow{Current: &signals.CurrentRead{At: 1_795_000_000_000_000}},
		Deadline: 5 * time.Second,
	}
	data, err := proto.Marshal(request.ToProto())
	require.NoError(t, err)
	return data
}

// What admission reads into the request is what the runtime reads, byte for byte.
func TestAdmissionDecodesWhatTheRuntimeDecodes(t *testing.T) {
	data := requestBytes(t)
	want := &signalspb.QueryRequest{}
	require.NoError(t, proto.Unmarshal(data, want))

	got := &signalspb.QueryRequest{}
	admit := newAdmission(got)
	require.NoError(t, proto.Unmarshal(data, admit))
	require.NoError(t, admit.err)
	require.True(t, proto.Equal(want, got))
}

func TestAnAdmissionThatRefusesReadsNothingIntoTheRequest(t *testing.T) {
	data := append(requestBytes(t), 0xf8, 0x06, 0x01) // field 111 as a varint: unknown to a host's message
	got := &signalspb.QueryRequest{}
	admit := newAdmission(got)
	require.NoError(t, proto.Unmarshal(data, admit), "the refusal is kept for the handler, and is not the codec's error")
	require.Error(t, admit.err)
	var refusal *signals.Error
	require.ErrorAs(t, admit.err, &refusal)
	require.Equal(t, signals.RuleWire, refusal.Rule)
	require.True(t, proto.Equal(&signalspb.QueryRequest{}, got), "a refused message is never decoded")
}

// FuzzAdmission feeds any bytes to the admission of a request: nothing panics, a message that is refused leaves the
// request empty, and a message that is admitted is the one that the runtime reads.
func FuzzAdmission(f *testing.F) {
	valid := requestBytes(f)
	f.Add(valid)
	f.Add(valid[:len(valid)/2])
	f.Add([]byte{})
	f.Add([]byte{0xff, 0xff, 0xff})
	f.Add(append(append([]byte{}, valid...), 0xf8, 0x06, 0x01))
	f.Fuzz(func(t *testing.T, data []byte) {
		got := &signalspb.QueryRequest{}
		admit := newAdmission(got)
		err := proto.Unmarshal(data, admit)
		if err != nil {
			return
		}
		if admit.err != nil {
			require.True(t, proto.Equal(&signalspb.QueryRequest{}, got))
			return
		}
		want := &signalspb.QueryRequest{}
		require.NoError(t, proto.Unmarshal(data, want))
		require.True(t, proto.Equal(want, got))
	})
}
