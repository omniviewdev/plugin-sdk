package minimal_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/signalstest"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/signalstest/minimal"
)

// This is the test that a provider has: it fills the memory of the provider, says to the kit what the memory holds, and
// runs the kit. Copy it with the provider.

const (
	at   = 1_795_000_000_000_000 // the instant of the reads, in microseconds
	step = 15_000_000            // 15 seconds
)

func pod(name string) resourcev2.Subject {
	return resourcev2.Subject{
		Route: resourcev2.AccessRoute{Connection: "prod"},
		Reference: &resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{
			Provider: "kubernetes", Authority: "auth-1", Type: "core/v1/Pod", ID: name,
			Scope: []resourcev2.ScopeEntry{{Dimension: "namespace", Value: "default"}},
		}},
	}
}

// rawRead asks for the samples of api-1 in a window with no step: the raw samples of the source, as they are.
func rawRead(from, to int64) signals.QueryRequest {
	return signals.QueryRequest{
		Connection: "prod", Signals: []string{minimal.CPU}, Deadline: time.Second,
		Subjects: []signals.QuerySubject{{PluginID: "kubernetes", Subject: pod("api-1")}},
		Window:   signals.ReadWindow{Range: &signals.Window{From: from, To: to}},
	}
}

func TestAReadOfRawSamplesReturnsTheSamplesOfTheWindow(t *testing.T) {
	p := minimal.New()
	p.CPU["api-1"] = []minimal.Sample{{At: 10, Value: 1}, {At: 12, Missing: true}, {At: 17, Value: 2}, {At: 99, Value: 3}}
	request := rawRead(10, 20)
	require.NoError(t, request.Validate())
	response, err := p.Query(t.Context(), request)
	require.NoError(t, err)
	require.Len(t, response.Frames, 1)
	require.NoError(t, response.Validate())
	frame := response.Frames[0]
	require.False(t, frame.Fields[0].OnGrid())
	require.Equal(t, []int64{10, 12, 17}, frame.Fields[0].Times)
	require.False(t, frame.Fields[1].IsNull(0))
	require.True(t, frame.Fields[1].IsNull(1), "the gap of the source is a null, never a zero")
	require.InDelta(t, 2, frame.Fields[1].Numbers[2], 0)
}

func TestAReadThatIsCancelledReturnsAtOnceWhateverItsShape(t *testing.T) {
	p := minimal.New()
	p.CPU["api-1"] = []minimal.Sample{{At: 10, Value: 1}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	grid := rawRead(10, 510)
	grid.Window.Range.Step = 5
	for name, request := range map[string]signals.QueryRequest{"raw": rawRead(10, 20), "grid": grid} {
		response, err := p.Query(ctx, request)
		require.NoError(t, err, name)
		require.Equal(t, signals.StatusFailed, response.Frames[0].Meta.Status, name)
	}
}

func TestTheMinimalProviderKeepsTheContract(t *testing.T) {
	from := int64(at - 3*step)
	p := minimal.New()
	p.CPU["api-1"] = []minimal.Sample{
		{At: from, Value: 0.25}, {At: from + step, Missing: true}, {At: from + 2*step, Value: 0.5},
	}
	p.CPU["api-2"] = []minimal.Sample{{At: from, Missing: true}} // the source has no value for api-2
	signalstest.Run(t, p, signalstest.Fixtures{
		Connection: "prod",
		Subjects: []signals.QuerySubject{
			{PluginID: "kubernetes", Subject: pod("api-1")},
			{PluginID: "kubernetes", Subject: pod("api-2")},
		},
		At:     at,
		Window: signals.Window{From: from, To: from + 2*step, Step: step},
		Numbers: []signalstest.Number{
			{Signal: minimal.Now, Subject: 0, Value: 0.5, ObservedAt: from + 2*step},
			{Signal: minimal.Now, Subject: 1, Gap: true},
		},
		Series: []signalstest.SeriesPoints{{
			Signal: minimal.CPU, Subject: 0, ObservedAt: from + 2*step,
			Points: []signalstest.Point{{At: from, Value: 0.25}, {At: from + step, Gap: true}, {At: from + 2*step, Value: 0.5}},
		}},
		Hold: p.Hold,
		Stream: &signalstest.Stream{
			Request: signals.OpenRequest{
				Connection: "prod", Origin: signals.QuerySubject{PluginID: "kubernetes", Subject: pod("api-1")},
				Signals: []string{minimal.Logs}, Selection: signals.DefaultSelection(), Follow: true,
			},
			Source: p.Lines,
		},
		Events: &signalstest.Events{
			Request: signals.OpenRequest{
				Connection: "prod", Origin: signals.QuerySubject{PluginID: "kubernetes", Subject: pod("api-1")},
				Signals: []string{minimal.Events}, Selection: signals.DefaultSelection(), Since: from, Follow: true,
			},
			Source: p.Happened,
		},
	})
}
