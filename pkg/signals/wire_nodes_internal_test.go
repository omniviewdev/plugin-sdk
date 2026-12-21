package signals

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

func nodeSubject(name string) resourcev2.Subject {
	incarnation := "uid-" + name
	return resourcev2.Subject{
		Route: resourcev2.AccessRoute{Connection: "prod"},
		Reference: &resourcev2.ResourceReference{
			Address: resourcev2.ResourceAddress{
				Provider: "kubernetes", Authority: "auth-1", Type: "core/v1/Pod", ID: name,
				Scope: []resourcev2.ScopeEntry{{Dimension: "namespace", Value: "default"}, {Dimension: "zone", Value: "a"}},
			},
			Incarnation: &incarnation,
		},
		Part: &resourcev2.Part{Kind: "container", Name: "main"},
	}
}

func nodeFrames(t *testing.T) map[string]Frame {
	t.Helper()
	labels := []Label{{Key: "a", Value: "1"}, {Key: "b", Value: "2"}, {Key: "c", Value: "3"}}
	series := NewGridSeries(SeriesSpec{
		Source: Source{PluginID: "p", ConnectionID: "prod", Native: true}, Rows: 2, Signal: "cpu", Unit: unit.Cores,
		Labels: labels,
	}, Grid{From: 1_795_000_000_000_000, Step: 15_000_000})
	_, err := series.AddSubject("p", nodeSubject("api-1"))
	require.NoError(t, err)
	series.Point(1)
	series.Point(2)
	seriesFrame, err := series.Frame()
	require.NoError(t, err)

	logs := NewLogs(LogsSpec{Rows: 1})
	pod, err := logs.AddSubject("p", nodeSubject("api-2"))
	require.NoError(t, err)
	source, err := logs.AddSource("api-2/main", pod, true, labels...)
	require.NoError(t, err)
	logs.Line(Line{Source: source, Time: 1_795_000_000_000_000, Body: []byte("line")})
	logsFrame, err := logs.Frame()
	require.NoError(t, err)

	numeric := NewNumeric(NumericSpec{Signal: "cpu", Unit: unit.Cores})
	wide, err := numeric.AddSubject("p", resourcev2.Subject{Route: resourcev2.AccessRoute{Connection: "prod"}})
	require.NoError(t, err)
	numeric.Value(wide, 1, 1_795_000_000_000_000)
	numericFrame, err := numeric.Frame()
	require.NoError(t, err)

	return map[string]Frame{
		"series": seriesFrame, "logs": logsFrame, "numeric": numericFrame,
		"no data": NoData(KindNumeric, StatusMissing, "gone"),
	}
}

// What Validate counts of a response is what admission counts of its bytes, message for message, which is what makes
// the limits of the sender and of the wire one set.
func TestTheNodesOfAFrameAreTheNodesThatAdmissionCounts(t *testing.T) {
	for name, frame := range nodeFrames(t) {
		t.Run(name, func(t *testing.T) {
			data, err := proto.MarshalOptions{Deterministic: true}.Marshal(frame.ToProto())
			require.NoError(t, err)
			s := wireScan{}
			require.Nil(t, s.message(data, wireRoots[signalsPackage+"Frame"].msg))
			require.Equal(t, s.nodes, frameNodes(&frame))
		})
	}
}
