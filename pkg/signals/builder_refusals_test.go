package signals_test

import (
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// refused returns the refusal that Frame gave, which must be one, and a *signals.Error of the rule.
func refused(t testing.TB, frame signals.Frame, err error, rule signals.Rule) *signals.Error {
	t.Helper()
	require.Error(t, err)
	require.Zero(t, frame, "a refused frame is not returned")
	return requireRefusal(t, err, rule)
}

// seriesWith builds a series on a grid with one point, after the spec is changed.
func seriesWith(change func(*signals.SeriesSpec)) (signals.Frame, error) {
	spec := signals.SeriesSpec{Signal: "cpu", Unit: unit.Cores}
	change(&spec)
	b := signals.NewGridSeries(spec, signals.Grid{From: testStart, Step: testStep})
	_, _ = b.AddSubject(testPlugin, clusterWide())
	b.Point(1)
	return b.Frame()
}

// seriesFrom makes a function that builds a series with the spec changed, for a case of a table.
func seriesFrom(change func(*signals.SeriesSpec)) func() (signals.Frame, error) {
	return func() (signals.Frame, error) { return seriesWith(change) }
}

// refusalCase is a builder that is used to break one rule, and the refusal that its Frame must give.
type refusalCase struct {
	name  string
	rule  signals.Rule
	field string
	build func() (signals.Frame, error)
}

func gridOf(b func(*signals.GridSeriesBuilder)) func() (signals.Frame, error) {
	return func() (signals.Frame, error) {
		series := signals.NewGridSeries(signals.SeriesSpec{Signal: "cpu"}, signals.Grid{From: testStart, Step: testStep})
		b(series)
		return series.Frame()
	}
}

func offGridOf(b func(*signals.SeriesBuilder)) func() (signals.Frame, error) {
	return func() (signals.Frame, error) {
		series := signals.NewSeries(signals.SeriesSpec{Signal: "cpu"})
		_, _ = series.AddSubject(testPlugin, clusterWide())
		b(series)
		return series.Frame()
	}
}

func numericOf(b func(*signals.NumericBuilder, uint32)) func() (signals.Frame, error) {
	return func() (signals.Frame, error) {
		numeric := signals.NewNumeric(signals.NumericSpec{Signal: "cpu"})
		n, _ := numeric.AddSubject(testPlugin, resource("a"))
		b(numeric, n)
		return numeric.Frame()
	}
}

func logsOf(b func(*signals.LogsBuilder)) func() (signals.Frame, error) {
	return func() (signals.Frame, error) {
		logs := signals.NewLogs(signals.LogsSpec{})
		b(logs)
		return logs.Frame()
	}
}

func eventsOf(b func(*signals.EventsBuilder)) func() (signals.Frame, error) {
	return func() (signals.Frame, error) {
		events := signals.NewEvents(signals.EventsSpec{})
		b(events)
		return events.Frame()
	}
}

func seriesRefusals() []refusalCase {
	cluster := func(b *signals.GridSeriesBuilder) {
		_, _ = b.AddSubject(testPlugin, clusterWide())
	}
	return []refusalCase{
		{"a NaN in a grid series", signals.RuleNumber, "value", gridOf(func(b *signals.GridSeriesBuilder) {
			cluster(b)
			b.Point(1)
			b.Point(math.NaN())
		})},
		{"an infinity in a grid series", signals.RuleNumber, "value", gridOf(func(b *signals.GridSeriesBuilder) {
			cluster(b)
			b.Point(math.Inf(1))
		})},
		{"a NaN in a series off a grid", signals.RuleNumber, "value", offGridOf(func(b *signals.SeriesBuilder) {
			b.Point(testStart, math.NaN())
		})},
		{"points that do not ascend", signals.RuleTimeOrder, "time", offGridOf(func(b *signals.SeriesBuilder) {
			b.Point(10, 1)
			b.Point(10, 2)
		})},
		{"a time beyond the range", signals.RuleSafeInt, "time", offGridOf(func(b *signals.SeriesBuilder) {
			b.Gap(signals.MaxSafeInt + 1)
		})},
		{"points outside the window", signals.RuleWindow, "time", offGridOf(func(b *signals.SeriesBuilder) {
			b.Point(100, 1)
			b.Window(0, 99)
		})},
		{"a window that goes backward", signals.RuleWindow, "", offGridOf(func(b *signals.SeriesBuilder) {
			b.Window(5, 4)
		})},
		{"a grid of no step", signals.RuleGrid, "time", func() (signals.Frame, error) {
			b := signals.NewGridSeries(signals.SeriesSpec{Signal: "cpu"}, signals.Grid{From: testStart})
			cluster(b)
			return b.Frame()
		}},
		{"a grid that runs out of the range of a window", signals.RuleGrid, "time", func() (signals.Frame, error) {
			end := signals.Grid{From: signals.MaxSafeInt - testStep, Step: testStep}
			b := signals.NewGridSeries(signals.SeriesSpec{Signal: "cpu"}, end)
			cluster(b)
			return b.Frame()
		}},
		{"a series with no subject", signals.RuleSubjectTable, "", gridOf(func(b *signals.GridSeriesBuilder) {
			b.Point(1)
		})},
		{"a series of two subjects", signals.RuleSubjectTable, "", gridOf(func(b *signals.GridSeriesBuilder) {
			_, _ = b.AddSubject(testPlugin, resource("a"))
			_, _ = b.AddSubject(testPlugin, resource("b"))
		})},
	}
}

func specRefusals() []refusalCase {
	return []refusalCase{
		{"a signal with no name", signals.RuleFieldName, "value", seriesFrom(func(s *signals.SeriesSpec) {
			s.Signal = ""
		})},
		{"a signal whose name is too long", signals.RuleFieldName, "value", seriesFrom(func(s *signals.SeriesSpec) {
			s.Signal = strings.Repeat("s", signals.MaxNameBytes+1)
		})},
		{"a unit that is not in the registry", signals.RuleUnit, "value", seriesFrom(func(s *signals.SeriesSpec) {
			s.Unit = "furlongs"
		})},
		{"more labels than the cap", signals.RuleLabels, "value", seriesFrom(func(s *signals.SeriesSpec) {
			s.Labels = labelSet(signals.MaxLabels+1, 4, 4)
		})},
		{"a label value that is too long, which is identity", signals.RuleLabels, "value",
			seriesFrom(func(s *signals.SeriesSpec) { s.Labels = labelSet(1, 4, signals.MaxLabelValueBytes+1) })},
		{"a label key that a window refuses", signals.RuleLabels, "value", seriesFrom(func(s *signals.SeriesSpec) {
			s.Labels = []signals.Label{{Key: "__proto__", Value: "x"}}
		})},
		{"an identity scope that is not one", signals.RuleIdentityScope, "", seriesFrom(func(s *signals.SeriesSpec) {
			s.IdentityScope = "uid"
		})},
		{"an observed time beyond the range", signals.RuleObservedAt, "", seriesFrom(func(s *signals.SeriesSpec) {
			s.ObservedAt = signals.MaxSafeInt + 1
		})},
		{"source text that is too long", signals.RuleSource, "", seriesFrom(func(s *signals.SeriesSpec) {
			s.Source.ConnectionID = strings.Repeat("c", signals.MaxIDBytes+1)
		})},
	}
}

func rowRefusals() []refusalCase {
	return []refusalCase{
		{"a NaN in a numeric frame", signals.RuleNumber, "value", numericOf(func(b *signals.NumericBuilder, n uint32) {
			b.Value(n, math.Inf(-1), 0)
		})},
		{"a numeric row that is ok and has no value", signals.RuleStatusValue, "status",
			numericOf(func(b *signals.NumericBuilder, n uint32) { b.NoValue(n, signals.StatusOK, 0) })},
		{"a numeric row of a status that is not one", signals.RuleEnum, "status",
			numericOf(func(b *signals.NumericBuilder, n uint32) { b.NoValue(n, "great", 0) })},
		{"a numeric time beyond the range", signals.RuleSafeInt, "observedAt",
			numericOf(func(b *signals.NumericBuilder, n uint32) { b.Value(n, 1, -signals.MaxSafeInt-1) })},
		{"a log line of a severity that is not one", signals.RuleEnum, "severity", logsOf(func(b *signals.LogsBuilder) {
			b.Line(signals.Line{Body: []byte("x"), Severity: "critical"})
		})},
		{"a log line of an origin that is not one", signals.RuleEnum, "origin", logsOf(func(b *signals.LogsBuilder) {
			b.Line(signals.Line{Body: []byte("x"), Origin: "future"})
		})},
		{"a log line of a time beyond the range", signals.RuleSafeInt, "time", logsOf(func(b *signals.LogsBuilder) {
			b.Line(signals.Line{Body: []byte("x"), Time: signals.MaxSafeInt + 1})
		})},
		{"an event of no severity", signals.RuleEnum, "severity", eventsOf(func(b *signals.EventsBuilder) {
			b.Event(signals.Event{ID: "e"})
		})},
		{"an event of no id", signals.RuleEventID, "id", eventsOf(func(b *signals.EventsBuilder) {
			b.Event(signals.Event{Severity: "info"})
		})},
		{"an event of an id that is too long, which is never cut", signals.RuleStringBytes, "id",
			eventsOf(func(b *signals.EventsBuilder) {
				b.Event(signals.Event{Severity: "info", ID: strings.Repeat("i", signals.MaxStringBytes+1)})
			})},
		{"an event of a count below zero", signals.RuleEventCount, "count", eventsOf(func(b *signals.EventsBuilder) {
			b.Event(signals.Event{Severity: "info", ID: "e", Count: -1})
		})},
		{"an event of a time beyond the range", signals.RuleSafeInt, "time", eventsOf(func(b *signals.EventsBuilder) {
			b.Event(signals.Event{Severity: "info", ID: "e", Last: signals.MaxSafeInt + 1})
		})},
	}
}

func TestTheBuilderRefusesWhatItCannotRepresent(t *testing.T) {
	var cases []refusalCase
	cases = append(cases, seriesRefusals()...)
	cases = append(cases, specRefusals()...)
	cases = append(cases, rowRefusals()...)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			frame, err := tc.build()
			refusal := refused(t, frame, err, tc.rule)
			require.Equal(t, tc.field, refusal.Field)
		})
	}
}

func TestTheFirstRefusalIsTheOneThatIsReturned(t *testing.T) {
	b := signals.NewGridSeries(signals.SeriesSpec{Signal: "cpu"}, signals.Grid{From: testStart, Step: testStep})
	_, err := b.AddSubject(testPlugin, clusterWide())
	require.NoError(t, err)
	b.Point(1)
	b.Point(math.NaN())
	b.Point(2)
	b.Point(math.Inf(1))
	frame, err := b.Frame()
	refusal := refused(t, frame, err, signals.RuleNumber)
	require.Equal(t, 1, refusal.Row, "the first refusal names the row that it was made at")
}

func TestABuilderCannotBeUsedAfterItsFrame(t *testing.T) {
	b := signals.NewGridSeries(signals.SeriesSpec{Signal: "cpu", Rows: 4}, signals.Grid{From: testStart, Step: testStep})
	_, err := b.AddSubject(testPlugin, clusterWide())
	require.NoError(t, err)
	b.Point(1)
	b.Point(2)
	frame, err := b.Frame()
	require.NoError(t, err)
	want := append([]float64(nil), frame.Fields[1].Numbers...)

	b.Point(3)
	b.Gap()
	_, err = b.AddSubject(testPlugin, resource("late"))
	require.ErrorIs(t, err, signals.ErrBuilderUsed)
	_, err = b.Frame()
	require.ErrorIs(t, err, signals.ErrBuilderUsed)
	require.Equal(t, want, frame.Fields[1].Numbers, "what the frame holds is not touched by a call that comes after it")
	require.Equal(t, 2, frame.Rows)
	require.Len(t, frame.Meta.Subjects, 1)
}
