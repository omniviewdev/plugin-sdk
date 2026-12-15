package signals_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

func TestAGridSeriesHoldsNoTimeAndItsWindow(t *testing.T) {
	labels := []signals.Label{{Key: "pod", Value: "api-1"}}
	observed := int64(testStart + 1)
	b := signals.NewGridSeries(signals.SeriesSpec{
		Source:        signals.Source{PluginID: testPlugin, ConnectionID: "prod", ProviderID: "metrics-server", Native: true},
		Rows:          4,
		Signal:        "cpu_usage",
		Display:       "CPU usage",
		Unit:          unit.Cores,
		Labels:        labels,
		IdentityScope: signals.ScopeIncarnation,
		ObservedAt:    observed,
	}, signals.Grid{From: testStart, Step: testStep})
	n, err := b.AddSubject(testPlugin, resource("api-1"))
	require.NoError(t, err)
	require.Zero(t, n)
	b.Point(0.5)
	b.Gap()
	b.Point(0.25)
	b.Gap()
	frame, err := b.Frame()
	require.NoError(t, err)

	require.NoError(t, frame.Validate(nil))
	require.Equal(t, signals.KindSeries, frame.Meta.Kind)
	require.Equal(t, signals.CurrentVersion(), frame.Meta.Version)
	require.Equal(t, signals.StatusOK, frame.Meta.Status)
	require.Equal(t, signals.ScopeIncarnation, frame.Meta.IdentityScope)
	require.Equal(t, &observed, frame.Meta.ObservedAt)
	require.Equal(t, signals.Source{
		PluginID: testPlugin, ConnectionID: "prod", ProviderID: "metrics-server", Native: true,
	}, frame.Meta.Source)
	require.Equal(t, signals.Truncation{}, frame.Meta.Truncated, "nothing was cut")
	require.Nil(t, frame.Meta.Seq)
	require.Equal(t, 4, frame.Rows)
	// The window is the grid, and ends at the last slot.
	require.Equal(t, &signals.Window{From: testStart, To: testStart + 3*testStep, Step: testStep}, frame.Meta.Window)

	times, value := frame.Fields[0], frame.Fields[1]
	require.Equal(t, "time", times.Name)
	require.Equal(t, signals.TypeTime, times.Type)
	require.Equal(t, signals.Grid{From: testStart, Step: testStep}, times.Grid)
	require.Nil(t, times.Times, "a grid stores no time for a point")
	require.True(t, times.OnGrid())
	for i := range 4 {
		require.Equal(t, int64(testStart)+int64(i)*testStep, times.TimeAt(i))
	}

	require.Equal(t, "cpu_usage", value.Name)
	require.Equal(t, "CPU usage", value.Display)
	require.Equal(t, signals.TypeNumber, value.Type)
	require.Equal(t, unit.Cores, value.Unit)
	require.Equal(t, labels, value.Labels)
	require.Same(t, &labels[0], &value.Labels[0], "the labels are kept as they were given, not copied")
	require.Equal(t, []float64{0.5, 0, 0.25, 0}, value.Numbers, "a gap holds zero in its place")
	require.Equal(t, []byte{0b0101}, value.Valid, "bit i of the validity is row i, least significant bit first")
	require.False(t, value.IsNull(0))
	require.True(t, value.IsNull(1), "a gap is a null, never a dropped point and never a zero")
	require.False(t, value.IsNull(2))
	require.True(t, value.IsNull(3))
}

func TestASeriesWithNoGapHasNoValidityBits(t *testing.T) {
	frame := podSeries(t, 20)
	require.Nil(t, frame.Fields[1].Valid, "nil says that every row has a value")
	require.Len(t, frame.Fields[1].Numbers, 20)
}

func TestAnEmptySeriesHasItsFieldsAndNoRows(t *testing.T) {
	for name, frame := range map[string]signals.Frame{"a grid": gridSeries(t, 0), "no grid": irregularSeries(t, 0)} {
		t.Run(name, func(t *testing.T) {
			require.Zero(t, frame.Rows)
			require.Len(t, frame.Fields, 2)
			require.Nil(t, frame.Fields[1].Numbers)
			require.Nil(t, frame.Fields[0].Times)
			require.NoError(t, frame.Validate(nil))
		})
	}
	grid := gridSeries(t, 0)
	require.Equal(t, &signals.Window{From: testStart, To: testStart, Step: testStep}, grid.Meta.Window)
}

func TestASeriesOffAGridHoldsItsOwnTimes(t *testing.T) {
	b := signals.NewSeries(signals.SeriesSpec{Signal: "latency", Unit: unit.Seconds})
	_, err := b.AddSubject(testPlugin, container("api-1", "main"))
	require.NoError(t, err)
	b.Point(testStart, 1)
	b.Gap(testStart + 1)
	b.Point(testStart+1_500_000, 3)
	b.Window(testStart-1, testStart+2_000_000)
	frame, err := b.Frame()
	require.NoError(t, err)

	require.NoError(t, frame.Validate(nil))
	require.Equal(t, []int64{testStart, testStart + 1, testStart + 1_500_000}, frame.Fields[0].Times)
	require.False(t, frame.Fields[0].OnGrid())
	require.Equal(t, &signals.Window{From: testStart - 1, To: testStart + 2_000_000}, frame.Meta.Window,
		"off a grid the step is zero")
	require.Equal(t, []float64{1, 0, 3}, frame.Fields[1].Numbers)
	require.True(t, frame.Fields[1].IsNull(1))
}

func TestASeriesWithNoUnitIsUnitless(t *testing.T) {
	b := signals.NewSeries(signals.SeriesSpec{Signal: "temperature"})
	_, err := b.AddSubject(testPlugin, clusterWide())
	require.NoError(t, err)
	frame, err := b.Frame()
	require.NoError(t, err)
	require.Equal(t, unit.None, frame.Fields[1].Unit, "a frame says none when a field has no unit")
	require.NoError(t, frame.Validate(nil))
}
