package signals_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// repairPair is a thing that the builder repairs and Validate refuses. The builder makes a frame from the input that
// needs the repair, and the frame says that it repaired it and is valid. The same frame with the text put back as it
// came, which is what a plugin that does not use the builder sends, is refused, by the rule that the builder's repair
// stands for.
type repairPair struct {
	name     string
	cause    signals.Cause
	rule     signals.Rule
	repaired func(t testing.TB) signals.Frame
	// bypassed changes the repaired frame to the frame that a plugin sends that did not use the builder.
	bypassed func(*signals.Frame)
}

func repairPairs() []repairPair {
	invalid := "bad\xff"
	long := func(n int) string { return strings.Repeat("x", n) }
	return []repairPair{
		{
			"a label that is not UTF-8", signals.CauseUTF8, signals.RuleLabels,
			func(testing.TB) signals.Frame {
				f, _ := seriesWith(func(s *signals.SeriesSpec) { s.Labels = []signals.Label{{Key: invalid, Value: "v"}} })
				return f
			},
			func(f *signals.Frame) { f.Fields[1].Labels[0].Key = invalid },
		},
		{
			"a name that is not UTF-8", signals.CauseUTF8, signals.RuleFieldName,
			func(testing.TB) signals.Frame {
				f, _ := seriesWith(func(s *signals.SeriesSpec) { s.Signal = invalid })
				return f
			},
			func(f *signals.Frame) { f.Fields[1].Name = invalid },
		},
		{
			"a display name that is not UTF-8", signals.CauseUTF8, signals.RuleDisplay,
			func(testing.TB) signals.Frame {
				f, _ := seriesWith(func(s *signals.SeriesSpec) { s.Display = invalid })
				return f
			},
			func(f *signals.Frame) { f.Fields[1].Display = invalid },
		},
		{
			"a display name over its cap", signals.CauseBytes, signals.RuleDisplay,
			func(testing.TB) signals.Frame {
				f, _ := seriesWith(func(s *signals.SeriesSpec) { s.Display = long(signals.MaxDisplayBytes + 1) })
				return f
			},
			func(f *signals.Frame) { f.Fields[1].Display = long(signals.MaxDisplayBytes + 1) },
		},
		{
			"a source text that is not UTF-8", signals.CauseUTF8, signals.RuleSource,
			func(testing.TB) signals.Frame {
				f, _ := seriesWith(func(s *signals.SeriesSpec) { s.Source.ProviderID = invalid })
				return f
			},
			func(f *signals.Frame) { f.Meta.Source.ProviderID = invalid },
		},
		{
			"a message that is not UTF-8", signals.CauseUTF8, signals.RuleMessage,
			func(testing.TB) signals.Frame { return signals.NoData(signals.KindLogs, signals.StatusFailed, invalid) },
			func(f *signals.Frame) { f.Meta.Message = invalid },
		},
		{
			"a message over its cap", signals.CauseBytes, signals.RuleMessage,
			func(testing.TB) signals.Frame {
				return signals.NoData(signals.KindLogs, signals.StatusFailed, long(signals.MaxMessageBytes+1))
			},
			func(f *signals.Frame) { f.Meta.Message = long(signals.MaxMessageBytes + 1) },
		},
		{
			"the id of a log source that is not UTF-8", signals.CauseUTF8, signals.RuleSourceEntry,
			func(t testing.TB) signals.Frame {
				b, _ := logsWithASource(t)
				pod, _ := b.AddSubject(testPlugin, resource("api-2"))
				source, err := b.AddSource(invalid, pod, true)
				require.NoError(t, err)
				b.Line(signals.Line{Source: source, Body: []byte("x")})
				frame, err := b.Frame()
				return mustFrame(t, frame, err)
			},
			func(f *signals.Frame) { f.Meta.Sources[1].ID = invalid },
		},
		{
			"a string value over its cap", signals.CauseBytes, signals.RuleStringBytes,
			func(t testing.TB) signals.Frame {
				b := signals.NewEvents(signals.EventsSpec{})
				pod, _ := b.AddSubject(testPlugin, resource("api-1"))
				b.Event(signals.Event{
					Severity: "info", Reason: long(signals.MaxStringBytes + 1), Subject: pod, ID: "e", Origin: "o",
				})
				frame, err := b.Frame()
				return mustFrame(t, frame, err)
			},
			func(f *signals.Frame) { setStrings(&f.Fields[3], long(signals.MaxStringBytes+1)) },
		},
		{
			"a log body over its cap", signals.CauseBytes, signals.RuleStringBytes,
			func(t testing.TB) signals.Frame {
				b, source := logsWithASource(t)
				b.Line(signals.Line{Source: source, Body: []byte(long(signals.MaxLogBodyBytes + 1))})
				frame, err := b.Frame()
				return mustFrame(t, frame, err)
			},
			func(f *signals.Frame) { setStrings(&f.Fields[1], long(signals.MaxLogBodyBytes+1)) },
		},
		{
			"a row past the cap on rows", signals.CauseRows, signals.RuleRows,
			func(t testing.TB) signals.Frame {
				b, source := logsWithASource(t)
				for range signals.MaxRows + 1 {
					b.Line(signals.Line{Source: source, Body: []byte("x")})
				}
				frame, err := b.Frame()
				return mustFrame(t, frame, err)
			},
			func(f *signals.Frame) { *f = padRows(*f, signals.MaxRows+1) },
		},
		{
			"a row past the cap on bytes", signals.CauseBytes, signals.RuleSize,
			func(t testing.TB) signals.Frame {
				b, source := logsWithASource(t)
				for range 5 {
					b.Line(signals.Line{Source: source, Body: []byte(long(signals.MaxLogBodyBytes))})
				}
				frame, err := b.Frame()
				return mustFrame(t, frame, err)
			},
			func(f *signals.Frame) { *f = padRows(*f, f.Rows+1) },
		},
	}
}

func TestBuilderRepairsAreWhatValidateRefusesWhenTheBuilderIsBypassed(t *testing.T) {
	for _, tc := range repairPairs() {
		t.Run(tc.name, func(t *testing.T) {
			repaired := tc.repaired(t)
			require.NoError(t, repaired.Validate(nil), "the frame that the builder made")
			require.Contains(t, repaired.Meta.Truncated.Causes, tc.cause, "says that it repaired")
			require.True(t, repaired.Meta.Truncated.Truncated)

			bypassed := repaired
			tc.bypassed(&bypassed)
			requireRule(t, bypassed.Validate(nil), tc.rule)
		})
	}
}
