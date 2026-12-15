package signals_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// session is the tables of a stream session, which a frame's Validate asks about the entries that the frame does not
// hold.
type session struct {
	subjects map[uint32]bool
	sources  map[uint32]bool
}

func (s session) HasSubject(n uint32) bool { return s.subjects[n] }
func (s session) HasSource(n uint32) bool  { return s.sources[n] }

// holding returns a session that holds the subjects and the log sources with the numbers given.
func holding(subjects, sources []uint32) session {
	s := session{subjects: make(map[uint32]bool), sources: make(map[uint32]bool)}
	for _, n := range subjects {
		s.subjects[n] = true
	}
	for _, n := range sources {
		s.sources[n] = true
	}
	return s
}

// neverAsked is tables that fail the test when they are asked, for a frame that is checked on its own.
type neverAsked struct{ t testing.TB }

func (n neverAsked) HasSubject(uint32) bool {
	n.t.Fatal("a query frame asked the tables of a session")
	return false
}

func (n neverAsked) HasSource(uint32) bool {
	n.t.Fatal("a query frame asked the tables of a session")
	return false
}

// The session of the stream frames below: it holds the subjects 3 to 9, and the log sources 4 and 5, and its counters
// are at 10 and 20.
func theSession() session { return holding([]uint32{3, 4, 5, 6, 7, 8, 9}, []uint32{4, 5}) }

// streamNumeric is a stream frame of a numeric signal: one subject that is new to the session, number 10, and rows for
// it and for two that the session holds.
func streamNumeric(t testing.TB) signals.Frame {
	t.Helper()
	b := signals.NewNumeric(signals.NumericSpec{
		Signal: "cpu_usage", Unit: unit.Cores, Stream: &signals.Stream{Seq: 7, FirstSubject: 10},
	})
	n, err := b.AddSubject(testPlugin, resource("new"))
	require.NoError(t, err)
	require.EqualValues(t, 10, n, "the first entry gets the session's counter")
	b.Value(n, 1, 0)
	b.Value(3, 2, 0)
	b.Value(4, 3, 0)
	frame, err := b.Frame()
	return mustFrame(t, frame, err)
}

// streamNumericOfTwo is a stream frame of a numeric signal with two subjects that are new to the session, 10 and 11.
func streamNumericOfTwo(t testing.TB) signals.Frame {
	t.Helper()
	b := signals.NewNumeric(signals.NumericSpec{Signal: "cpu", Stream: &signals.Stream{Seq: 1, FirstSubject: 10}})
	for _, name := range []string{"a", "b"} {
		n, err := b.AddSubject(testPlugin, resource(name))
		require.NoError(t, err)
		b.Value(n, 1, 0)
	}
	frame, err := b.Frame()
	return mustFrame(t, frame, err)
}

// streamSeries is a stream frame of a series with the given number of new subjects: the entries of a session's series
// are added by the first frame, and the frames after it have none.
func streamSeries(t testing.TB, subjects int) signals.Frame {
	t.Helper()
	spec := signals.SeriesSpec{Signal: "cpu_usage", Stream: &signals.Stream{Seq: 8, FirstSubject: 10}}
	b := signals.NewGridSeries(spec, signals.Grid{From: testStart, Step: testStep})
	for i := range subjects {
		_, err := b.AddSubject(testPlugin, resource("pod-"+string(rune('a'+i))))
		require.NoError(t, err)
	}
	b.Point(1)
	frame, err := b.Frame()
	return mustFrame(t, frame, err)
}

// streamLogs is a stream frame of logs with two sources that are new to the session, numbers 20 and 21, of a subject
// that the session holds, number 3.
func streamLogs(t testing.TB) signals.Frame {
	t.Helper()
	b := signals.NewLogs(signals.LogsSpec{Stream: &signals.Stream{Seq: 9, FirstSubject: 10, FirstSource: 20}})
	first, err := b.AddSource("a", 3, true)
	require.NoError(t, err)
	second, err := b.AddSource("b", 3, false)
	require.NoError(t, err)
	b.Line(signals.Line{Source: first, Body: []byte("one")})
	b.Line(signals.Line{Source: second, Body: []byte("two")})
	b.Line(signals.Line{Source: 4, Body: []byte("a line of a source that the session holds")})
	frame, err := b.Frame()
	return mustFrame(t, frame, err)
}

// streamCase is a rule case of a stream frame, which is checked with the tables of a session.
func streamCase(name string, rule signals.Rule, field string, row int, tables signals.Tables, frame frameFn) ruleCase {
	return ruleCase{name: name, rule: rule, field: field, row: row, tables: tables, frame: frame}
}

func streamCases() []ruleCase {
	held := theSession()
	twoSubjects := func(t testing.TB) signals.Frame { return streamSeries(t, 1) }
	return []ruleCase{
		streamCase("a row of a subject that neither the frame nor the session holds", signals.RuleSubjectRef,
			"subject", 1, held, with(streamNumeric, func(f *signals.Frame) { f.Fields[0].Refs[1] = 77 })),
		streamCase("a new subject whose number the session holds", signals.RuleSubjectTable,
			"subjects", 0, holding([]uint32{3, 4, 10}, nil), streamNumeric),
		streamCase("new subjects that are not numbered one after another", signals.RuleSubjectTable,
			"subjects", 1, held, with(streamNumericOfTwo, func(f *signals.Frame) { f.Meta.Subjects[1].N = 12 })),
		streamCase("a stream series with two new subjects", signals.RuleSubjectTable, "", signals.NoRow, held,
			with(twoSubjects, func(f *signals.Frame) {
				second := signals.SubjectEntry{N: 11, PluginID: testPlugin, Subject: clusterWide()}
				f.Meta.Subjects = append(f.Meta.Subjects, second)
			})),
		streamCase("a new log source of a subject that no table holds", signals.RuleSourceEntry,
			"sources", 1, held, with(streamLogs, func(f *signals.Frame) { f.Meta.Sources[1].Subject = 40 })),
		streamCase("a new log source whose number the session holds", signals.RuleSourceTable,
			"sources", 0, holding([]uint32{3}, []uint32{4, 20}), streamLogs),
		streamCase("a line of a log source that no table holds", signals.RuleSourceRef,
			"source", 2, holding([]uint32{3}, nil), streamLogs),
	}
}

func TestEachRuleOfAStreamFrame(t *testing.T) {
	runCases(t, streamCases())
}

func TestAStreamFrameNamesWhatItsSessionHolds(t *testing.T) {
	held := theSession()
	for name, frame := range map[string]signals.Frame{
		"numeric":                      streamNumeric(t),
		"a series with no new subject": streamSeries(t, 0),
		"a series with a new subject":  streamSeries(t, 1),
		"logs":                         streamLogs(t),
	} {
		t.Run(name, func(t *testing.T) {
			require.NotNil(t, frame.Meta.Seq, "the frame is a stream frame")
			require.NoError(t, frame.Validate(held))
		})
	}
	numeric := streamNumeric(t)
	requireRule(t, numeric.Validate(holding(nil, nil)), signals.RuleSubjectRef)
	logs := streamLogs(t)
	requireRule(t, logs.Validate(holding([]uint32{3}, nil)), signals.RuleSourceRef)
}

// A stream frame's new entries are numbered from the session's counter, and a query frame's from 0.
func TestStreamFramesAreNumberedFromTheSessionsCounter(t *testing.T) {
	frame := streamLogs(t)
	require.Equal(t, uint32(20), frame.Meta.Sources[0].N)
	require.Equal(t, uint32(21), frame.Meta.Sources[1].N)
	require.Equal(t, uint64(9), *frame.Meta.Seq)
	query := logsFrame(t, 4)
	require.Nil(t, query.Meta.Seq)
	require.Equal(t, uint32(0), query.Meta.Sources[0].N)
	require.Equal(t, uint32(0), query.Meta.Subjects[0].N)
}

// A query frame is self-contained: whatever tables it is given, it does not ask them.
func TestAQueryFrameDoesNotAskTheTables(t *testing.T) {
	for kind, frame := range kinds(t) {
		t.Run(string(kind), func(t *testing.T) {
			require.NoError(t, frame.Validate(neverAsked{t}))
		})
	}
}

// A stream frame that has its rows and its tables checked with no session is not valid: it would pass for a frame whose
// rows name nothing.
func TestAStreamFrameNeedsItsSession(t *testing.T) {
	frame := streamNumeric(t)
	requireRule(t, frame.Validate(nil), signals.RuleStream)
}

// sentinel is text of a plugin that no refusal may hold.
const sentinel = "SENTINEL-OF-A-PLUGIN"

func sentinelCases() map[string]ruleCase {
	long := func(n int) string { return sentinel + strings.Repeat("x", n) }
	value := func(f *signals.Frame) *signals.Field { return &f.Fields[seriesValue] }
	entry := func(f *signals.Frame) *signals.SubjectEntry { return &f.Meta.Subjects[0] }
	return map[string]ruleCase{
		"a field name": fieldRule("", signals.RuleFieldName, "value", signals.NoRow, with(gridBase, func(f *signals.Frame) {
			value(f).Name = long(signals.MaxNameBytes)
		})),
		"a duplicate": fieldRule("", signals.RuleFieldName, "value", signals.NoRow, with(gridBase, func(f *signals.Frame) {
			f.Fields[seriesTime].Name, value(f).Name = sentinel, sentinel
		})),
		"a display name": fieldRule("", signals.RuleDisplay, "value", signals.NoRow, with(gridBase, func(f *signals.Frame) {
			value(f).Display = long(signals.MaxDisplayBytes)
		})),
		"a label key": fieldRule("", signals.RuleLabels, "value", signals.NoRow, with(gridBase, func(f *signals.Frame) {
			value(f).Labels[0].Key = sentinel + "\xff"
		})),
		"a label value": fieldRule("", signals.RuleLabels, "value", signals.NoRow, with(gridBase, func(f *signals.Frame) {
			value(f).Labels[0].Value = long(signals.MaxLabelValueBytes)
		})),
		"a unit": fieldRule("", signals.RuleUnit, "value", signals.NoRow, with(gridBase, func(f *signals.Frame) {
			value(f).Unit = unit.ID(sentinel)
		})),
		"a message": frameRule("", signals.RuleMessage, func(testing.TB) signals.Frame {
			f := signals.NoData(signals.KindLogs, signals.StatusFailed, "")
			f.Meta.Message = long(signals.MaxMessageBytes)
			return f
		}),
		"a source text": frameRule("", signals.RuleSource, with(gridBase, func(f *signals.Frame) {
			f.Meta.Source.DatasourceKind = sentinel + "\xff"
		})),
		"a plugin id": fieldRule("", signals.RuleSubjectEntry, "subjects", 0, with(gridBase, func(f *signals.Frame) {
			entry(f).PluginID = sentinel + "\xff"
		})),
		"a route": fieldRule("", signals.RuleSubjectEntry, "subjects", 0, with(gridBase, func(f *signals.Frame) {
			entry(f).Subject.Route.Connection = sentinel + "\xff"
		})),
		"an address": fieldRule("", signals.RuleSubjectEntry, "subjects", 0, with(podBase, func(f *signals.Frame) {
			entry(f).Subject.Reference.Address.Type = sentinel + "\xff"
		})),
		"an address key": fieldRule("", signals.RuleAddressKey, "subjects", 0, with(podBase, func(f *signals.Frame) {
			entry(f).AddressKey = sentinel
		})),
		"a part": fieldRule("", signals.RuleSubjectEntry, "subjects", 0, with(podBase, func(f *signals.Frame) {
			entry(f).Subject.Part = &resourcev2.Part{Kind: sentinel + "\xff", Name: "main"}
		})),
		"a log source id": fieldRule("", signals.RuleSourceEntry, "sources", 0, with(logsBase, func(f *signals.Frame) {
			f.Meta.Sources[0].ID = long(signals.MaxSourceIDBytes)
		})),
		"a log source label": fieldRule("", signals.RuleSourceEntry, "sources", 0, with(logsBase, func(f *signals.Frame) {
			f.Meta.Sources[0].Labels = []signals.Label{{Key: sentinel, Value: "1"}, {Key: sentinel, Value: "2"}}
		})),
	}
}

func TestARefusalHoldsNoTextOfAPlugin(t *testing.T) {
	for name, tc := range sentinelCases() {
		t.Run(name, func(t *testing.T) {
			frame := tc.frame(t)
			refusal := requireRefusal(t, frame.Validate(nil), tc.rule)
			for _, text := range []string{refusal.Error(), refusal.Field, refusal.Detail, string(refusal.Rule)} {
				require.NotContains(t, text, sentinel)
			}
		})
	}
}

func TestValidateSourceChecksOneEntryByItself(t *testing.T) {
	valid := signals.SourceEntry{ID: "api-1/main", Labels: []signals.Label{{Key: "container", Value: "main"}}}
	require.NoError(t, signals.ValidateSource(valid))
	for name, entry := range map[string]signals.SourceEntry{
		"no id":              {},
		"an id not UTF-8":    {ID: "a\xff"},
		"an id too long":     {ID: strings.Repeat("a", signals.MaxSourceIDBytes+1)},
		"too many labels":    {ID: "a", Labels: labelSet(signals.MaxLabels+1, 4, 4)},
		"a long label key":   {ID: "a", Labels: labelSet(1, signals.MaxSourceLabelKeyBytes+1, 4)},
		"a long label value": {ID: "a", Labels: labelSet(1, 4, signals.MaxSourceLabelValueBytes+1)},
	} {
		t.Run(name, func(t *testing.T) {
			requireRule(t, signals.ValidateSource(entry), signals.RuleSourceEntry)
		})
	}
}
