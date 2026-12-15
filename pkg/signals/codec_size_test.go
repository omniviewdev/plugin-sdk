package signals_test

import (
	"bytes"
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// The sizes of the wires are what the format controls, and they are asserted in bytes: a number of bytes does not
// depend on the machine. The budgets are the plan's rows for a series of 10,000 points: at most 10 bytes a point in
// protobuf, and the window JSON at most 120 KiB on a grid and 200 KiB off it. Those hold for the dataset that the
// budget is stated for, which is threeDecimals. The dataset of the window benchmark of S0 has values of 17 digits, so
// that its window JSON cannot be as small whatever the format is: the values alone are about 19 bytes of text each. Its
// sizes are reported and not asserted.

// threeDecimals is the dataset that the window budgets are stated for: the values of S0's dataset (0.25 + i%97/389)
// rounded to three decimals, which is what a metric of a percent or of cores has once a source has rounded it.
func threeDecimals(i int) float64 { return math.Round(sampleValue(i)*1000) / 1000 }

// codecSeries builds a series of rows points for a connection-wide subject, on a grid or off it, with the values
// given. Off a grid the times are S0's: a step of 15 seconds with a jitter of (i%7)*137 ms.
func codecSeries(tb testing.TB, rows int, grid bool, value func(i int) float64) signals.Frame {
	tb.Helper()
	spec := signals.SeriesSpec{
		Rows: rows, Signal: "cpu_usage", Display: "CPU usage", Unit: unit.Cores,
		Labels:        []signals.Label{{Key: "pod", Value: "api-7d9c8b5f5-x1"}},
		IdentityScope: signals.ScopeIncarnation,
	}
	var (
		point func(i int)
		frame func() (signals.Frame, error)
	)
	if grid {
		series := signals.NewGridSeries(spec, signals.Grid{From: testStart, Step: testStep})
		_, err := series.AddSubject(testPlugin, clusterWide())
		require.NoError(tb, err)
		point = func(i int) { series.Point(value(i)) }
		frame = series.Frame
	} else {
		series := signals.NewSeries(spec)
		_, err := series.AddSubject(testPlugin, clusterWide())
		require.NoError(tb, err)
		at := int64(testStart)
		point = func(i int) {
			series.Point(at, value(i))
			at += testStep + int64(i%7)*137_000
		}
		frame = series.Frame
	}
	for i := range rows {
		point(i)
	}
	out, err := frame()
	return mustFrame(tb, out, err)
}

func TestAGridSeriesCostsAtMostTenBytesAPointInProtobuf(t *testing.T) {
	const budget = 10
	frame := codecSeries(t, signals.MaxPoints, true, threeDecimals)
	size := len(marshal(t, frame.ToProto()))
	require.LessOrEqual(t, size, budget*signals.MaxPoints, "a point is a double and a validity bit: 8.125 bytes")
	t.Logf("a series of %d points on a grid: %d bytes in protobuf, %.3f bytes a point",
		signals.MaxPoints, size, float64(size)/signals.MaxPoints)
}

// The time of a series on a grid is its start and its step, and nothing for a point, in both wires.
func TestTheTimeOfAGridSeriesCostsTheSameAtAnyLength(t *testing.T) {
	short, long := codecSeries(t, 100, true, threeDecimals), codecSeries(t, signals.MaxPoints, true, threeDecimals)

	require.Equal(t, timeFieldJSON(t, jsonOf(t, short)), timeFieldJSON(t, jsonOf(t, long)),
		"the time field of the window JSON is the same text, from and step")
	require.JSONEq(t, `{"n":"time","t":"time","g":[1795000000000000,15000000]}`, timeFieldJSON(t, jsonOf(t, long)))

	shortTime, longTime := short.ToProto().GetFields()[seriesTime], long.ToProto().GetFields()[seriesTime]
	require.Empty(t, longTime.GetTimes(), "the protobuf holds no time for a point")
	require.Equal(t, marshal(t, shortTime), marshal(t, longTime), "and the same bytes for the time field at any length")
}

// timeFieldJSON returns the text of the first field of a document of the window JSON, which is the time of a series.
func timeFieldJSON(t testing.TB, window []byte) string {
	t.Helper()
	_, rest, found := bytes.Cut(window, []byte(`"f":[`))
	require.True(t, found)
	field, _, found := bytes.Cut(rest, []byte(`,{"n":"cpu_usage"`))
	require.True(t, found)
	return string(field)
}

func TestTheWindowJSONOfASeriesOfThreeDecimalsFitsItsBudget(t *testing.T) {
	const (
		gridBudget      = 120 << 10
		irregularBudget = 200 << 10
	)
	grid := jsonOf(t, codecSeries(t, signals.MaxPoints, true, threeDecimals))
	irregular := jsonOf(t, codecSeries(t, signals.MaxPoints, false, threeDecimals))
	require.LessOrEqual(t, len(grid), gridBudget, "10,000 points on a grid, values of three decimals")
	require.LessOrEqual(t, len(irregular), irregularBudget, "10,000 points off a grid, values of three decimals")
	t.Logf("window JSON of %d points of three decimals: %.1f KiB on a grid (%.2f B/point), %.1f KiB off it (%.2f B/point)",
		signals.MaxPoints, kib(grid), perPoint(grid), kib(irregular), perPoint(irregular))
}

// The sizes that are reported and not asserted: S0's dataset, whose 17-digit values cannot make a window of 120 KiB,
// and the series off a grid in protobuf, which has a step of four bytes a point and not eight.
func TestTheSizesThatAreReportedAndNotAsserted(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value func(int) float64
	}{{"S0's dataset (17 digits)", sampleValue}, {"three decimals", threeDecimals}} {
		for _, grid := range []bool{true, false} {
			frame := codecSeries(t, signals.MaxPoints, grid, tc.value)
			window, wire := jsonOf(t, frame), marshal(t, frame.ToProto())
			shape := map[bool]string{true: "on a grid", false: "off a grid"}[grid]
			t.Logf("%s, %s: window JSON %.1f KiB (%.2f B/point), protobuf %.1f KiB (%.3f B/point)",
				tc.name, shape, kib(window), perPoint(window), kib(wire), perPoint(wire))
		}
	}
}

func kib(data []byte) float64      { return float64(len(data)) / 1024 }
func perPoint(data []byte) float64 { return float64(len(data)) / signals.MaxPoints }
