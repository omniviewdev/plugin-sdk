package signals_test

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/severity"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

const (
	testPlugin = "kubernetes"
	// testStart is a Tuesday in 2026, in microseconds since the Unix epoch.
	testStart = 1_795_000_000_000_000
	// testStep is the step of a grid, 15 seconds in microseconds.
	testStep = 15_000_000
)

// resource returns the subject of the pod with the name given, reached through the connection "prod".
func resource(name string) resourcev2.Subject {
	incarnation := "uid-" + name
	return resourcev2.Subject{
		Route: resourcev2.AccessRoute{Connection: "prod"},
		Reference: &resourcev2.ResourceReference{
			Address: resourcev2.ResourceAddress{
				Provider:  "kubernetes",
				Authority: "auth-1",
				Type:      "core/v1/Pod",
				Scope:     []resourcev2.ScopeEntry{{Dimension: "namespace", Value: "default"}},
				ID:        name,
			},
			Incarnation: &incarnation,
		},
	}
}

// container returns the subject of a container of the pod with the name given.
func container(pod, name string) resourcev2.Subject {
	s := resource(pod)
	s.Part = &resourcev2.Part{Kind: "container", Name: name}
	return s
}

// clusterWide returns the subject that names a connection and no resource.
func clusterWide() resourcev2.Subject {
	return resourcev2.Subject{Route: resourcev2.AccessRoute{Connection: "prod"}}
}

// sampleValue is the value of point i of the series that the tests and the benchmarks build: S0's dataset, which has
// values of 17 digits.
func sampleValue(i int) float64 { return 0.25 + float64(i%97)/389 }

// mustFrame returns the frame of a builder, and fails the test when the builder refuses it.
func mustFrame(t testing.TB, frame signals.Frame, err error) signals.Frame {
	t.Helper()
	require.NoError(t, err)
	return frame
}

// gridSeries builds a series of rows points on a grid with a gap at every 10th point, for a connection-wide subject.
func gridSeries(t testing.TB, rows int) signals.Frame {
	t.Helper()
	b := signals.NewGridSeries(signals.SeriesSpec{
		Source:        signals.Source{PluginID: testPlugin, ConnectionID: "prod", Native: true},
		Rows:          rows,
		Signal:        "cpu_usage",
		Display:       "CPU usage",
		Unit:          unit.Cores,
		Labels:        []signals.Label{{Key: "pod", Value: "api-1"}, {Key: "container", Value: "main"}},
		IdentityScope: signals.ScopeIncarnation,
	}, signals.Grid{From: testStart, Step: testStep})
	_, err := b.AddSubject(testPlugin, clusterWide())
	require.NoError(t, err)
	for i := range rows {
		if i%10 == 9 {
			b.Gap()
			continue
		}
		b.Point(sampleValue(i))
	}
	frame, err := b.Frame()
	return mustFrame(t, frame, err)
}

// podSeries builds a series on a grid for a subject that names a resource, with every point present.
func podSeries(t testing.TB, rows int) signals.Frame {
	t.Helper()
	b := signals.NewGridSeries(signals.SeriesSpec{Rows: rows, Signal: "memory", Unit: unit.Bytes},
		signals.Grid{From: testStart, Step: testStep})
	_, err := b.AddSubject(testPlugin, resource("api-1"))
	require.NoError(t, err)
	for i := range rows {
		b.Point(float64(i) * 1024)
	}
	frame, err := b.Frame()
	return mustFrame(t, frame, err)
}

// irregularSeries builds a series that is not on a grid: a step with jitter, and a gap at every 7th point.
func irregularSeries(t testing.TB, rows int) signals.Frame {
	t.Helper()
	b := signals.NewSeries(signals.SeriesSpec{Rows: rows, Signal: "latency", Unit: unit.Seconds})
	_, err := b.AddSubject(testPlugin, container("api-1", "main"))
	require.NoError(t, err)
	at := int64(testStart)
	for i := range rows {
		if i%7 == 6 {
			b.Gap(at)
		} else {
			b.Point(at, sampleValue(i))
		}
		at += testStep + int64(i%7)*137_000
	}
	frame, err := b.Frame()
	return mustFrame(t, frame, err)
}

// numericFrame builds the current value of a signal for rows pods. The first row of every 4 has no value, with a status
// that says why, and the pods have an observed time except every 5th.
func numericFrame(t testing.TB, rows int) signals.Frame {
	t.Helper()
	b := signals.NewNumeric(signals.NumericSpec{
		Rows: rows, Signal: "cpu_usage", Display: "CPU usage", Unit: unit.Cores, IdentityScope: signals.ScopeName,
	})
	for i := range rows {
		n, err := b.AddSubject(testPlugin, resource("pod-"+strconv.Itoa(i)))
		require.NoError(t, err)
		observed := int64(testStart + i)
		if i%5 == 4 {
			observed = 0
		}
		if i%4 == 0 {
			b.NoValue(n, signals.StatusMissing, observed)
			continue
		}
		b.Value(n, float64(i)/10, observed)
	}
	frame, err := b.Frame()
	return mustFrame(t, frame, err)
}

// logsFrame builds rows lines of two sources of one pod. Every 10th line is a system line, every 7th has no
// severity, every 13th is a replay line, and the 5th is a continuation piece with no time.
func logsFrame(t testing.TB, rows int) signals.Frame {
	t.Helper()
	b := signals.NewLogs(signals.LogsSpec{Rows: rows})
	pod, err := b.AddSubject(testPlugin, resource("api-1"))
	require.NoError(t, err)
	first, err := b.AddSource("api-1/main", pod, true, signals.Label{Key: "container", Value: "main"})
	require.NoError(t, err)
	second, err := b.AddSource("api-1/sidecar", pod, false)
	require.NoError(t, err)
	levels := severity.All()
	for i := range rows {
		line := signals.Line{
			Source:   first,
			Time:     int64(testStart + i*1000),
			Body:     []byte("line " + strconv.Itoa(i) + " of the log"),
			Severity: levels[i%len(levels)],
			Replay:   i%13 == 0,
		}
		switch {
		case i%2 == 1:
			line.Source = second
		case i%7 == 0:
			line.Severity = ""
		}
		switch {
		case i%10 == 9:
			line.Origin = signals.OriginSystem
		case i == 5:
			line.Time = 0
		}
		b.Line(line)
	}
	frame, err := b.Frame()
	return mustFrame(t, frame, err)
}

// eventsFrame builds rows events of two pods that are not in order: the newest is in the middle. Every 3rd event has
// a last occurrence and a count, which grows with it.
func eventsFrame(t testing.TB, rows int) signals.Frame {
	t.Helper()
	b := signals.NewEvents(signals.EventsSpec{Rows: rows})
	pods := make([]uint32, 2)
	for i := range pods {
		n, err := b.AddSubject(testPlugin, resource("pod-"+strconv.Itoa(i)))
		require.NoError(t, err)
		pods[i] = n
	}
	levels := severity.All()
	for i := range rows {
		event := signals.Event{
			Time:     int64(testStart + ((i*7)%rows)*1_000_000),
			Severity: levels[i%len(levels)],
			Reason:   "Reason" + strconv.Itoa(i%5),
			Message:  "message of event " + strconv.Itoa(i),
			Subject:  pods[i%2],
			ID:       "event-" + strconv.Itoa(i),
			Origin:   "kubelet",
		}
		if i%3 == 0 {
			event.Last = event.Time + 5_000_000
			event.Count = int64(i%9 + 1)
		}
		b.Event(event)
	}
	frame, err := b.Frame()
	return mustFrame(t, frame, err)
}

// kinds returns a valid frame of each kind, with the name that the tests call it by.
func kinds(t testing.TB) map[signals.Kind]signals.Frame {
	t.Helper()
	return map[signals.Kind]signals.Frame{
		signals.KindSeries:  gridSeries(t, 40),
		signals.KindNumeric: numericFrame(t, 12),
		signals.KindLogs:    logsFrame(t, 30),
		signals.KindEvents:  eventsFrame(t, 20),
	}
}

// requireRefusal fails the test unless err is a refusal by the rule, and returns it.
func requireRefusal(t testing.TB, err error, rule signals.Rule) *signals.Error {
	t.Helper()
	var refusal *signals.Error
	require.ErrorAs(t, err, &refusal, "the error is a *signals.Error")
	require.Equal(t, rule, refusal.Rule, "%v", err)
	return refusal
}

// requireRule fails the test unless err is a refusal by the rule.
func requireRule(t testing.TB, err error, rule signals.Rule) {
	t.Helper()
	_ = requireRefusal(t, err, rule)
}
