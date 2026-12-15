package signals_test

import (
	"strconv"
	"testing"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/severity"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// A benchmark case is a frame of rows rows that a provider builds, with the dataset of S0's window benchmark: values
// of 17 digits (0.25 + i%97/389), a step of 15 seconds and, off a grid, a jitter of (i%7)*137 ms.
type benchCase struct {
	name  string
	rows  int
	build func(b *testing.B) signals.Frame
}

func benchCases() []benchCase {
	// The ids of the events are made once, so that what the benchmark measures is the builder, and not the provider's
	// own strings.
	ids := make([]string, signals.MaxRows)
	for i := range ids {
		ids[i] = "event-" + strconv.Itoa(i)
	}
	return []benchCase{
		{"series-10000-grid", signals.MaxPoints, func(b *testing.B) signals.Frame {
			return benchSeries(b, signals.MaxPoints, true)
		}},
		{"series-10000-irregular", signals.MaxPoints, func(b *testing.B) signals.Frame {
			return benchSeries(b, signals.MaxPoints, false)
		}},
		{"numeric-256", signals.MaxSubjects, benchNumeric},
		{"logs-10000", signals.MaxRows, benchLogs},
		{"events-10000", signals.MaxRows, func(b *testing.B) signals.Frame { return benchEvents(b, ids) }},
	}
}

func benchSeries(b *testing.B, rows int, grid bool) signals.Frame {
	spec := signals.SeriesSpec{
		Rows: rows, Signal: "cpu_usage", Display: "CPU usage", Unit: unit.Cores,
		Labels:        []signals.Label{{Key: "pod", Value: "api-7d9c8b5f5-x1"}},
		IdentityScope: signals.ScopeIncarnation,
	}
	var (
		points func(i int)
		frame  func() (signals.Frame, error)
		add    func(string, resourcev2.Subject) (uint32, error)
	)
	if grid {
		series := signals.NewGridSeries(spec, signals.Grid{From: testStart, Step: testStep})
		points = func(i int) { series.Point(sampleValue(i)) }
		frame, add = series.Frame, series.AddSubject
	} else {
		series := signals.NewSeries(spec)
		at := int64(testStart)
		points = func(i int) {
			series.Point(at, sampleValue(i))
			at += testStep + int64(i%7)*137_000
		}
		frame, add = series.Frame, series.AddSubject
	}
	if _, err := add(testPlugin, container("api-7d9c8b5f5-x1", "main")); err != nil {
		b.Fatal(err)
	}
	for i := range rows {
		points(i)
	}
	out, err := frame()
	if err != nil {
		b.Fatal(err)
	}
	return out
}

func benchNumeric(b *testing.B) signals.Frame {
	series := signals.NewNumeric(signals.NumericSpec{
		Rows: signals.MaxSubjects, Signal: "cpu_usage", Unit: unit.Cores, IdentityScope: signals.ScopeName,
	})
	for i := range signals.MaxSubjects {
		n, err := series.AddSubject(testPlugin, resource("api-"+strconv.Itoa(i)))
		if err != nil {
			b.Fatal(err)
		}
		if i%16 == 15 {
			series.NoValue(n, signals.StatusMissing, 0)
			continue
		}
		series.Value(n, sampleValue(i), int64(testStart+i))
	}
	out, err := series.Frame()
	if err != nil {
		b.Fatal(err)
	}
	return out
}

func benchLogs(b *testing.B) signals.Frame {
	body := []byte("2026-12-14T10:00:00.000Z INFO request served method=GET path=/api/v1/pods status=200 took=3ms")
	logs := signals.NewLogs(signals.LogsSpec{Rows: signals.MaxRows, Bytes: signals.MaxRows * len(body)})
	pod, err := logs.AddSubject(testPlugin, resource("api-1"))
	if err != nil {
		b.Fatal(err)
	}
	var sources [2]uint32
	label := signals.Label{Key: "container", Value: "c"}
	for i := range sources {
		if sources[i], err = logs.AddSource("api-1/c"+strconv.Itoa(i), pod, true, label); err != nil {
			b.Fatal(err)
		}
	}
	levels := severity.All()
	for i := range signals.MaxRows {
		logs.Line(signals.Line{
			Source: sources[i&1], Time: int64(testStart + i*1000), Body: body, Severity: levels[i%len(levels)], Replay: i < 100,
		})
	}
	out, err := logs.Frame()
	if err != nil {
		b.Fatal(err)
	}
	return out
}

func benchEvents(b *testing.B, ids []string) signals.Frame {
	events := signals.NewEvents(signals.EventsSpec{Rows: signals.MaxRows})
	var pods [2]uint32
	for i := range pods {
		n, err := events.AddSubject(testPlugin, resource("pod-"+strconv.Itoa(i)))
		if err != nil {
			b.Fatal(err)
		}
		pods[i] = n
	}
	levels := severity.All()
	for i := range signals.MaxRows {
		// Newest first, as a provider that already has them in order adds them: nothing is sorted.
		event := signals.Event{
			Time: int64(testStart + (signals.MaxRows-i)*1_000_000), Severity: levels[i%len(levels)], Reason: "BackOff",
			Message: "Back-off restarting failed container main in pod api-1", Subject: pods[i&1],
			ID: ids[i], Origin: "kubelet",
		}
		if i%3 == 0 {
			event.Last, event.Count = event.Time, int64(i%9+1)
		}
		events.Event(event)
	}
	out, err := events.Frame()
	if err != nil {
		b.Fatal(err)
	}
	return out
}

// BenchmarkFrameBuildValidate is the cost of what a provider does to answer with a frame of the largest size of each
// kind: make it with a builder that is told the number of its rows, and check it as admission does. The series is the
// plan's row, "Go frame build and validate, 10,000-point series". Each reports the time of a row (ns/point).
//
//	go test ./pkg/signals -run '^$' -bench '^BenchmarkFrameBuildValidate$' -benchmem -count 5 -benchtime 500ms
func BenchmarkFrameBuildValidate(b *testing.B) {
	for _, tc := range benchCases() {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				frame := tc.build(b)
				if err := frame.Validate(nil); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(tc.rows), "ns/point")
		})
	}
}

// BenchmarkFrameValidate is the check alone, of the frames that BenchmarkFrameBuildValidate builds. The numeric frame
// is the cost of the address keys of 256 subjects, which are computed again, one for each.
func BenchmarkFrameValidate(b *testing.B) {
	for _, tc := range benchCases() {
		b.Run(tc.name, func(b *testing.B) {
			frame := tc.build(b)
			b.ReportAllocs()
			for b.Loop() {
				if err := frame.Validate(nil); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(tc.rows), "ns/point")
		})
	}
}
