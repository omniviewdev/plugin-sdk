package signals_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// goldenCase is a frame that has a golden file of each wire, and the tables that its session holds if it is a stream
// frame.
type goldenCase struct {
	name   string
	frame  signals.Frame
	tables signals.Tables
}

// sessionTables is what the session of a stream frame already held: the numbers below the first of the frame.
type sessionTables struct{ subjects, sources uint32 }

func (s sessionTables) HasSubject(n uint32) bool { return n < s.subjects }
func (s sessionTables) HasSource(n uint32) bool  { return n < s.sources }

// goldenSource is where the data of the golden frames came from.
func goldenSource() signals.Source {
	return signals.Source{
		PluginID: testPlugin, ConnectionID: "prod", ProviderID: "metrics", DatasourceUID: "ds-1",
		DatasourceKind: "prometheus",
	}
}

// goldenCases returns every frame that has golden files, in the order of their names. A case is added here and then
// UPDATE_GOLDEN=1 writes its files.
func goldenCases(t testing.TB) []goldenCase {
	t.Helper()
	cases := []goldenCase{
		{name: "series-grid", frame: goldenGridSeries(t)},
		{name: "series-irregular", frame: goldenIrregularSeries(t)},
		{name: "numeric", frame: goldenNumeric(t)},
		{name: "logs", frame: goldenLogs(t)},
		{name: "events", frame: goldenEvents(t)},
		{name: "truncated", frame: goldenTruncated(t)},
		{name: "stream-logs", frame: goldenStreamLogs(t), tables: sessionTables{subjects: 7, sources: 11}},
		{name: "empty-series", frame: goldenEmptySeries(t)},
		{name: "empty-numeric", frame: goldenEmpty(t, signals.KindNumeric)},
		{name: "empty-logs", frame: goldenEmpty(t, signals.KindLogs)},
		{name: "empty-events", frame: goldenEmpty(t, signals.KindEvents)},
	}
	return append(cases, goldenNoData()...)
}

// goldenNoData returns a frame that holds no data for each status that says that there is none, which is every status
// but ok, and has a kind for each of them in turn. The last has a message that is not UTF-8, which the builder repairs.
func goldenNoData() []goldenCase {
	messages := []string{
		"", "this signal is not supported by the source", "access to the source was denied", "",
		"the subject has no counterpart in the source", "two series match the subject", "the source answered with \xff",
	}
	kinds := signals.Kinds()
	var out []goldenCase
	for i, status := range signals.Statuses()[1:] {
		out = append(out, goldenCase{
			name:  "nodata-" + string(status),
			frame: signals.NoData(kinds[i%len(kinds)], status, messages[i]),
		})
	}
	return out
}

func goldenGridSeries(t testing.TB) signals.Frame {
	t.Helper()
	b := signals.NewGridSeries(signals.SeriesSpec{
		Source: goldenSource(), Rows: 12, Signal: "cpu_usage", Display: "CPU usage", Unit: unit.Cores,
		Labels:        []signals.Label{{Key: "pod", Value: "api-7d9c8b5f5-x1"}, {Key: "container", Value: "main"}},
		IdentityScope: signals.ScopeIncarnation, ObservedAt: testStart + 11*testStep,
	}, signals.Grid{From: testStart, Step: testStep})
	_, err := b.AddSubject(testPlugin, container("api-7d9c8b5f5-x1", "main"))
	require.NoError(t, err)
	for i := range 12 {
		if i == 3 || i == 4 || i == 9 {
			b.Gap()
			continue
		}
		b.Point(sampleValue(i))
	}
	frame, err := b.Frame()
	return mustFrame(t, frame, err)
}

func goldenIrregularSeries(t testing.TB) signals.Frame {
	t.Helper()
	b := signals.NewSeries(signals.SeriesSpec{
		Rows: 9, Signal: "latency", Unit: unit.Seconds, IdentityScope: signals.ScopeName,
	})
	_, err := b.AddSubject(testPlugin, resource("api-1"))
	require.NoError(t, err)
	at := int64(testStart)
	for i := range 9 {
		if i == 4 {
			b.Gap(at)
		} else {
			b.Point(at, sampleValue(i))
		}
		at += testStep + int64(i%7)*137_000
	}
	b.Window(testStart-testStep, at)
	frame, err := b.Frame()
	return mustFrame(t, frame, err)
}

func goldenNumeric(t testing.TB) signals.Frame {
	t.Helper()
	b := signals.NewNumeric(signals.NumericSpec{
		Source: goldenSource(), Rows: 3, Signal: "cpu_usage", Display: "CPU usage", Unit: unit.Cores,
		IdentityScope: signals.ScopeName,
	})
	pod, err := b.AddSubject(testPlugin, resource("api-1"))
	require.NoError(t, err)
	part, err := b.AddSubject(testPlugin, container("api-1", "main"))
	require.NoError(t, err)
	cluster, err := b.AddSubject(testPlugin, clusterWide())
	require.NoError(t, err)
	b.Value(pod, 0.3525, testStart)
	b.NoValue(part, signals.StatusMissing, 0)
	b.NoValue(cluster, signals.StatusDenied, testStart+testStep)
	frame, err := b.Frame()
	return mustFrame(t, frame, err)
}

func goldenLogs(t testing.TB) signals.Frame {
	t.Helper()
	b := signals.NewLogs(signals.LogsSpec{Source: goldenSource(), Rows: 10})
	pod, err := b.AddSubject(testPlugin, resource("api-1"))
	require.NoError(t, err)
	main, err := b.AddSource("api-1/main", pod, true, signals.Label{Key: "container", Value: "main"})
	require.NoError(t, err)
	sidecar, err := b.AddSource("api-1/sidecar", pod, false)
	require.NoError(t, err)
	lines := []signals.Line{
		{Source: main, Time: testStart, Body: []byte("GET /api/v1/pods 200"), Severity: severity.Info},
		{
			Source: sidecar, Time: testStart + 1000, Body: []byte("said \"hi\" \\ back\nand\ttabbed"),
			Severity: severity.Warning,
		},
		{Source: main, Time: 0, Body: []byte("...continued from the line before")},
		{Source: main, Time: testStart + 2000, Body: []byte("a line from before"), Severity: severity.Debug, Replay: true},
		{Source: sidecar, Time: testStart + 3000, Body: []byte("restarted: back-off"), Origin: signals.OriginSystem},
		{Source: main, Time: testStart + 4000, Body: []byte("ok\xff\xfe! \xc3")},
		{Source: main, Time: testStart + 5000, Body: []byte("<b>&</b> \u2028 caf\u00e9 \U0001F600"), Severity: severity.Info},
		{
			Source: sidecar, Time: testStart + 3500, Body: []byte("last words"), Severity: severity.Error,
			Origin: signals.OriginPrevious,
		},
		{Source: main, Time: testStart + 6000, Severity: severity.Fatal},
		{Source: main, Time: testStart + 7000, Body: []byte("\x01\x1f"), Severity: severity.Trace},
	}
	for _, line := range lines {
		b.Line(line)
	}
	frame, err := b.Frame()
	return mustFrame(t, frame, err)
}

func goldenEvents(t testing.TB) signals.Frame {
	t.Helper()
	b := signals.NewEvents(signals.EventsSpec{Source: goldenSource(), Rows: 4})
	pod, err := b.AddSubject(testPlugin, resource("api-1"))
	require.NoError(t, err)
	node, err := b.AddSubject(testPlugin, clusterWide())
	require.NoError(t, err)
	events := []signals.Event{
		{
			Time: testStart + 2_000_000, Severity: severity.Warning, Reason: "BackOff", Message: "Back-off restarting",
			Subject: pod, ID: "e-1", Origin: "kubelet", Last: testStart + 9_000_000, Count: 3,
		},
		{
			Time: testStart + 5_000_000, Severity: severity.Info, Reason: "Pulled", Message: "Image pulled",
			Subject: pod, ID: "e-2", Origin: "kubelet",
		},
		{
			Time: testStart + 1_000_000, Severity: severity.Error, Reason: "NodeNotReady", Message: "Node is not ready",
			Subject: node, ID: "e-3", Origin: "node-controller", Count: 7,
		},
		{
			Time: testStart + 3_000_000, Severity: severity.Info, Reason: "Scheduled", Message: "Assigned to a node",
			Subject: pod, ID: "e-4", Origin: "scheduler", Last: testStart + 4_000_000,
		},
	}
	for _, event := range events {
		b.Event(event)
	}
	frame, err := b.Frame()
	return mustFrame(t, frame, err)
}

// goldenTruncated is a frame that says that every cause cut something.
func goldenTruncated(t testing.TB) signals.Frame {
	t.Helper()
	b := signals.NewSeries(signals.SeriesSpec{Rows: 3, Signal: "requests", Unit: unit.CountPerSecond})
	_, err := b.AddSubject(testPlugin, clusterWide())
	require.NoError(t, err)
	b.Point(testStart, 1.5)
	b.Point(testStart+testStep, 2.25)
	b.Point(testStart+2*testStep, 3)
	frame, err := b.Frame()
	require.NoError(t, err)
	frame.Meta.Truncated = signals.Cut(signals.Causes()...)
	return frame
}

// goldenStreamLogs is a stream frame: it has a Seq, and the tables hold only the entries that are new to its session,
// which are numbered from the session's counter.
func goldenStreamLogs(t testing.TB) signals.Frame {
	t.Helper()
	b := signals.NewLogs(signals.LogsSpec{
		Source: goldenSource(), Rows: 3, Stream: &signals.Stream{Seq: 42, FirstSubject: 7, FirstSource: 11},
	})
	pod, err := b.AddSubject(testPlugin, resource("api-2"))
	require.NoError(t, err)
	source, err := b.AddSource("api-2/main", pod, true)
	require.NoError(t, err)
	for i := range 3 {
		b.Line(signals.Line{Source: source, Time: testStart + int64(i)*1000, Body: []byte("line"), Severity: severity.Info})
	}
	frame, err := b.Frame()
	return mustFrame(t, frame, err)
}

func goldenEmptySeries(t testing.TB) signals.Frame {
	t.Helper()
	b := signals.NewGridSeries(signals.SeriesSpec{Source: goldenSource(), Signal: "cpu_usage", Unit: unit.Cores},
		signals.Grid{From: testStart, Step: testStep})
	_, err := b.AddSubject(testPlugin, clusterWide())
	require.NoError(t, err)
	frame, err := b.Frame()
	return mustFrame(t, frame, err)
}

// goldenEmpty is the frame of a kind that has its fields and no row.
func goldenEmpty(t testing.TB, kind signals.Kind) signals.Frame {
	t.Helper()
	var (
		frame signals.Frame
		err   error
	)
	switch kind {
	case signals.KindNumeric:
		spec := signals.NumericSpec{Source: goldenSource(), Signal: "cpu_usage", Unit: unit.Cores}
		frame, err = signals.NewNumeric(spec).Frame()
	case signals.KindLogs:
		frame, err = signals.NewLogs(signals.LogsSpec{Source: goldenSource()}).Frame()
	case signals.KindEvents:
		frame, err = signals.NewEvents(signals.EventsSpec{Source: goldenSource()}).Frame()
	case signals.KindSeries:
		t.Fatal("goldenEmptySeries makes the empty series")
	}
	return mustFrame(t, frame, err)
}
