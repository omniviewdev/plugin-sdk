package signals_test

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// runs is how many times AllocsPerRun runs a function, which it averages over.
const runs = 20

// allocs is the number of allocations of one call of f.
func allocs(f func()) int { return int(testing.AllocsPerRun(runs, f)) }

// checkAllocs is the number of allocations of one Validate of the frame.
func checkAllocs(t testing.TB, frame signals.Frame) int {
	return allocs(func() {
		if err := frame.Validate(nil); err != nil {
			t.Fatal(err)
		}
	})
}

// buildGridSeries builds a series of rows points on a grid for the subject, and makes the frame. A builder that is
// given the rows makes each column once, so what it allocates does not depend on the number of points.
func buildGridSeries(t testing.TB, rows int, presized bool, subject func(*signals.GridSeriesBuilder)) signals.Frame {
	labels := []signals.Label{{Key: "pod", Value: "api-1"}}
	spec := signals.SeriesSpec{Signal: "cpu_usage", Unit: unit.Cores, Labels: labels}
	if presized {
		spec.Rows = rows
	}
	b := signals.NewGridSeries(spec, signals.Grid{From: testStart, Step: testStep})
	subject(b)
	for i := range rows {
		if i%10 == 9 {
			b.Gap()
		} else {
			b.Point(sampleValue(i))
		}
	}
	frame, err := b.Frame()
	require.NoError(t, err)
	return frame
}

func addClusterWide(b *signals.GridSeriesBuilder) { _, _ = b.AddSubject(testPlugin, clusterWide()) }
func addPod(b *signals.GridSeriesBuilder)         { _, _ = b.AddSubject(testPlugin, resource("api-1")) }

// Building and checking a series that the builder was told the length of allocates the same number of times whatever
// that length is: appending a point allocates nothing, and the columns are made once. The subject here is
// connection-wide, so that its address key, which allocates, is not in the count.
func TestBuildingAndCheckingASeriesAllocatesTheSameAtAnyLength(t *testing.T) {
	cycle := func(rows int) int {
		return allocs(func() {
			frame := buildGridSeries(t, rows, true, addClusterWide)
			if err := frame.Validate(nil); err != nil {
				t.Fatal(err)
			}
		})
	}
	short, long := cycle(100), cycle(signals.MaxPoints)
	require.Equal(t, short, long, "100 points and 10,000 points allocate as often")
	t.Logf("a pre-sized series of any length: %d allocations to build and to check, connection-wide subject", long)
}

// A logs builder that is told the number of lines and the bytes of their bodies makes its columns and its blob once,
// so that what it allocates does not depend on the number of lines.
func TestBuildingLogsWithTheirSizeAllocatesTheSameAtAnyLength(t *testing.T) {
	body := []byte("2026-12-14T10:00:00.000Z INFO request served method=GET path=/api/v1/pods status=200")
	cycle := func(lines int) int {
		return allocs(func() {
			b := signals.NewLogs(signals.LogsSpec{Rows: lines, Bytes: lines * len(body)})
			pod, _ := b.AddSubject(testPlugin, clusterWide())
			source, _ := b.AddSource("api-1/main", pod, true)
			for i := range lines {
				b.Line(signals.Line{Source: source, Time: int64(i), Body: body, Severity: severity.Info, Replay: i < 10})
			}
			if _, err := b.Frame(); err != nil {
				t.Fatal(err)
			}
		})
	}
	require.Equal(t, cycle(100), cycle(signals.MaxRows), "100 lines and 10,000 lines allocate as often")
}

// An unsized builder allocates when a column grows, which is a few times as the length doubles: the difference
// between the two lengths is at most the growth steps of the value column and of its validity bits.
func TestAnUnsizedBuilderAllocatesOnlyToGrowItsColumns(t *testing.T) {
	cycle := func(rows int, presized bool) int {
		return allocs(func() { buildGridSeries(t, rows, presized, addClusterWide) })
	}
	sized, unsized := cycle(signals.MaxPoints, true), cycle(signals.MaxPoints, false)
	const growthSteps = 2 * 14 // log2(10,000), rounded up, for the values and for the validity bits.
	require.Greater(t, unsized, sized)
	require.LessOrEqual(t, unsized-sized, growthSteps, "only column growth allocates")
	require.Equal(t, cycle(100, true), sized, "and a builder that is told the length never grows")
}

// skipUnderRace skips a test that compares the allocations of address keys. The key is made by encoding/json, which
// keeps its encoder state in a pool, and the race detector makes a pool drop what is put in it at random, so that the
// count of one key is not the same from one call to the next.
func skipUnderRace(t *testing.T) {
	t.Helper()
	if raceDetector {
		t.Skip("the race detector makes the allocations of an address key vary from call to call")
	}
}

// Validate allocates nothing for a series whose subject is connection-wide, whatever the length of the series.
func TestValidatingASeriesOfAConnectionAllocatesNothing(t *testing.T) {
	shortWide := buildGridSeries(t, 100, true, addClusterWide)
	longWide := buildGridSeries(t, signals.MaxPoints, true, addClusterWide)
	require.Zero(t, checkAllocs(t, shortWide), "a series with a connection-wide subject is validated with no allocation")
	require.Zero(t, checkAllocs(t, longWide), "whatever its length")
}

// A subject that names a resource costs the computation of its address key, which allocates the same number of times
// for one subject whatever the length of the series.
func TestValidatingASeriesOfAResourceAllocatesForItsKeyOnly(t *testing.T) {
	skipUnderRace(t)
	shortPod := buildGridSeries(t, 100, true, addPod)
	longPod := buildGridSeries(t, signals.MaxPoints, true, addPod)
	short, long := checkAllocs(t, shortPod), checkAllocs(t, longPod)
	require.Equal(t, short, long, "the key of the one subject is computed once, at any length")
	require.Positive(t, long, "and computing the address key allocates, which this package cannot avoid")
	t.Logf("a series of a resource: %d allocations to check, which are those of one address key", long)

	irregularShort, irregularLong := irregularSeries(t, 100), irregularSeries(t, signals.MaxPoints)
	require.Equal(t, checkAllocs(t, irregularShort), checkAllocs(t, irregularLong),
		"a series off a grid is checked as often at any length")
}

// A logs frame is columns and a blob, and checking one allocates nothing for its lines: the same number of times at any
// number of them, which is the address keys of its one subject.
func TestValidatingLogsAllocatesNothingForItsLines(t *testing.T) {
	skipUnderRace(t)
	require.Equal(t, checkAllocs(t, logsFrame(t, 100)), checkAllocs(t, logsFrame(t, signals.MaxRows)))
}

// The check of a numeric frame and the check of an events frame make one set, for the most rows that there can be: a
// table of the rows seen so far. Its allocation is one whatever the number of rows, and the subjects here are
// connection-wide so that the address keys of resources, which allocate, are not in the count.
func TestValidatingNumericAndEventsAllocateOnceForTheirSet(t *testing.T) {
	numeric := func(rows int) signals.Frame {
		b := signals.NewNumeric(signals.NumericSpec{Signal: "cpu", Rows: rows})
		for i := range rows {
			subject := clusterWide()
			subject.Route.Connection = "cluster-" + strconv.Itoa(i)
			n, err := b.AddSubject(testPlugin, subject)
			require.NoError(t, err)
			b.Value(n, float64(i), testStart)
		}
		frame, err := b.Frame()
		require.NoError(t, err)
		return frame
	}
	events := func(rows int) signals.Frame {
		b := signals.NewEvents(signals.EventsSpec{Rows: rows})
		pod, err := b.AddSubject(testPlugin, clusterWide())
		require.NoError(t, err)
		for i := range rows {
			b.Event(signals.Event{
				Time: int64(rows - i), Severity: severity.Info, Subject: pod, ID: "event-" + strconv.Itoa(i),
			})
		}
		frame, err := b.Frame()
		require.NoError(t, err)
		return frame
	}
	require.Equal(t, 1, checkAllocs(t, numeric(10)), "the set of the subjects of 10 rows")
	require.Equal(t, 1, checkAllocs(t, numeric(signals.MaxSubjects)), "the set of the subjects of 256 rows")
	require.Equal(t, 1, checkAllocs(t, events(100)), "the set of the ids of 100 events")
	require.Equal(t, 1, checkAllocs(t, events(signals.MaxRows)), "the set of the ids of 10,000 events")
}

func TestSizeAllocatesNothing(t *testing.T) {
	frame := eventsFrame(t, 30)
	var size int
	require.Zero(t, allocs(func() { size = frame.Size() }))
	require.Positive(t, size)
}
