package signals_test

import (
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// The places of the fields of each kind in a frame, as the kind's schema gives them.
const (
	seriesTime  = 0
	seriesValue = 1

	numericSubject = 0
	numericValue   = 1
	numericStatus  = 2
	numericTime    = 3

	logsTime     = 0
	logsBody     = 1
	logsSeverity = 2
	logsSource   = 3
	logsOrigin   = 4
	logsReplay   = 5

	eventsTime     = 0
	eventsLast     = 1
	eventsSeverity = 2
	eventsReason   = 3
	eventsMessage  = 4
	eventsSubject  = 5
	eventsCount    = 6
	eventsID       = 7
	eventsOrigin   = 8
)

// anyRow is the row of a case that does not say which row its refusal names, because the fixture's order decides.
const anyRow = -2

// frameFn makes a frame for a test.
type frameFn = func(testing.TB) signals.Frame

// ruleCase is a frame that breaks one rule and nothing else, and what the refusal must say.
type ruleCase struct {
	name   string
	rule   signals.Rule
	field  string
	row    int
	frame  frameFn
	tables signals.Tables
}

// frameRule is a case whose refusal is about the frame as a whole: no field and no row.
func frameRule(name string, rule signals.Rule, frame frameFn) ruleCase {
	return ruleCase{name: name, rule: rule, row: signals.NoRow, frame: frame}
}

// fieldRule is a case whose refusal is about a field, by its role, and a row of it when row is not NoRow.
func fieldRule(name string, rule signals.Rule, field string, row int, frame frameFn) ruleCase {
	return ruleCase{name: name, rule: rule, field: field, row: row, frame: frame}
}

func runCases(t *testing.T, cases []ruleCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			frame := tc.frame(t)
			refusal := requireRefusal(t, frame.Validate(tc.tables), tc.rule)
			require.Equal(t, tc.field, refusal.Field, "the field of the refusal")
			if tc.row != anyRow {
				require.Equal(t, tc.row, refusal.Row, "the row of the refusal")
			}
			require.NotEmpty(t, refusal.Detail)
		})
	}
}

// Functions that make the frames that the cases change: one of each kind, and a few more.
func gridBase(t testing.TB) signals.Frame    { return gridSeries(t, 40) }
func offGridBase(t testing.TB) signals.Frame { return irregularSeries(t, 40) }
func podBase(t testing.TB) signals.Frame     { return podSeries(t, 5) }
func numericBase(t testing.TB) signals.Frame { return numericFrame(t, 12) }
func logsBase(t testing.TB) signals.Frame    { return logsFrame(t, 30) }
func eventsBase(t testing.TB) signals.Frame  { return eventsFrame(t, 20) }

func TestBuiltFramesAreValid(t *testing.T) {
	denied := signals.NoData(signals.KindEvents, signals.StatusDenied, "the caller may not read it")
	for name, frame := range map[string]signals.Frame{
		"a series on a grid":                gridSeries(t, 40),
		"a series of one point":             gridSeries(t, 1),
		"a series of no point":              gridSeries(t, 0),
		"a series that names a resource":    podSeries(t, 40),
		"a series off a grid":               irregularSeries(t, 40),
		"a series off a grid of no point":   irregularSeries(t, 0),
		"a numeric frame":                   numericFrame(t, 12),
		"a numeric frame of no row":         numericFrame(t, 0),
		"a numeric frame of a row":          numericFrame(t, 1),
		"a logs frame":                      logsFrame(t, 30),
		"a logs frame of no line":           logsFrame(t, 0),
		"an events frame":                   eventsFrame(t, 20),
		"an events frame of no event":       eventsFrame(t, 0),
		"a frame of no data":                denied,
		"a frame of no data and no message": signals.NoData(signals.KindLogs, signals.StatusMissing, ""),
	} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, frame.Validate(nil))
		})
	}
}

// A log line may have no time, which a continuation piece of a long line has, and a severity may be null.
func TestALogLineMayHaveNoTimeAndNoSeverity(t *testing.T) {
	frame := logsFrame(t, 30)
	require.Zero(t, frame.Fields[logsTime].Times[5], "the fixture's 5th line has no time")
	require.True(t, frame.Fields[logsSeverity].IsNull(0), "the fixture's first line has no severity")
	require.NoError(t, frame.Validate(nil))
}

func TestEachRuleOfAKind(t *testing.T) {
	t.Run("series", func(t *testing.T) { runCases(t, seriesCases()) })
	t.Run("numeric", func(t *testing.T) { runCases(t, numericCases()) })
	t.Run("logs", func(t *testing.T) { runCases(t, logsCases()) })
	t.Run("events", func(t *testing.T) { runCases(t, eventsCases()) })
}

func seriesCases() []ruleCase {
	window := func(from, to, step int64) *signals.Window { return &signals.Window{From: from, To: to, Step: step} }
	return []ruleCase{
		frameRule("a series without its subject", signals.RuleSubjectTable, with(gridBase, func(f *signals.Frame) {
			f.Meta.Subjects = nil
		})),
		frameRule("a series of two subjects", signals.RuleSubjectTable, with(gridBase, func(f *signals.Frame) {
			second := signals.SubjectEntry{N: 1, PluginID: testPlugin, Subject: clusterWide()}
			f.Meta.Subjects = append(f.Meta.Subjects, second)
		})),
		fieldRule("a window with a step and a time field that is not on a grid", signals.RuleGrid, "time", signals.NoRow,
			with(offGridBase, func(f *signals.Frame) { f.Meta.Window = window(0, testStart*2, testStep) })),
		fieldRule("a grid and a window without a step", signals.RuleGrid, "time", signals.NoRow,
			with(gridBase, func(f *signals.Frame) { f.Meta.Window.Step = 0 })),
		fieldRule("a grid that starts where the window does not", signals.RuleGrid, "time", signals.NoRow,
			with(gridBase, func(f *signals.Frame) { f.Fields[seriesTime].Grid.From++ })),
		fieldRule("a grid of another step than the window's", signals.RuleGrid, "time", signals.NoRow,
			with(gridBase, func(f *signals.Frame) { f.Fields[seriesTime].Grid.Step++ })),
		fieldRule("a time field on a grid in a logs frame", signals.RuleGrid, "time", signals.NoRow,
			with(logsBase, func(f *signals.Frame) {
				f.Fields[logsTime].Times = nil
				f.Fields[logsTime].Grid = signals.Grid{From: testStart, Step: testStep}
			})),
		fieldRule("two points at one time", signals.RuleTimeOrder, "time", 3, with(offGridBase, func(f *signals.Frame) {
			times := f.Fields[seriesTime].Times
			times[3] = times[2]
		})),
		fieldRule("a point before the one before it", signals.RuleTimeOrder, "time", 7,
			with(offGridBase, func(f *signals.Frame) {
				times := f.Fields[seriesTime].Times
				times[7] = times[5]
			})),
		fieldRule("a grid that ends after its window", signals.RuleWindow, "time", signals.NoRow,
			with(gridBase, func(f *signals.Frame) { f.Meta.Window.To-- })),
		fieldRule("points before the start of the window", signals.RuleWindow, "time", signals.NoRow,
			with(offGridBase, func(f *signals.Frame) {
				times := f.Fields[seriesTime].Times
				f.Meta.Window = window(times[1], times[len(times)-1], 0)
			})),
		fieldRule("points after the end of the window", signals.RuleWindow, "time", signals.NoRow,
			with(offGridBase, func(f *signals.Frame) {
				times := f.Fields[seriesTime].Times
				f.Meta.Window = window(times[0], times[len(times)-2], 0)
			})),
		fieldRule("a grid that runs out of the range of a window", signals.RuleSafeInt, "time", signals.NoRow,
			with(gridBase, func(f *signals.Frame) {
				from := int64(signals.MaxSafeInt - testStep)
				f.Meta.Window = window(from, signals.MaxSafeInt, testStep)
				f.Fields[seriesTime].Grid = signals.Grid{From: from, Step: testStep}
			})),
		fieldRule("a grid whose step is more than the range allows", signals.RuleSafeInt, "time", signals.NoRow,
			with(gridBase, func(f *signals.Frame) {
				f.Meta.Window = window(-signals.MaxSafeInt, signals.MaxSafeInt, signals.MaxSafeInt)
				f.Fields[seriesTime].Grid = signals.Grid{From: -signals.MaxSafeInt, Step: signals.MaxSafeInt}
			})),
	}
}

func numericCases() []ruleCase {
	return []ruleCase{
		fieldRule("two rows for one subject", signals.RuleSubjectDuplicate, "subject", 4,
			with(numericBase, func(f *signals.Frame) {
				refs := f.Fields[numericSubject].Refs
				refs[4] = refs[3]
			})),
		fieldRule("a row that is ok and has no value", signals.RuleStatusValue, "value", 1,
			with(numericBase, func(f *signals.Frame) {
				value := &f.Fields[numericValue]
				value.Valid[0] &^= 1 << 1
				value.Numbers[1] = 0
			})),
		fieldRule("a row that is not ok and has a value", signals.RuleStatusValue, "value", 0,
			with(numericBase, func(f *signals.Frame) {
				value := &f.Fields[numericValue]
				value.Valid[0] |= 1
				value.Numbers[0] = 1.5
			})),
	}
}

func logsCases() []ruleCase {
	return []ruleCase{
		fieldRule("a line of a source that no table holds", signals.RuleSourceRef, "source", 2,
			with(logsBase, func(f *signals.Frame) { f.Fields[logsSource].Refs[2] = 2 })),
		fieldRule("a log body that holds a clipboard write", signals.RuleLogBody, "body", 1,
			logWithBody("x\x1b]52;c;aGk=\x07")),
	}
}

func eventsCases() []ruleCase {
	return []ruleCase{
		fieldRule("an event that is newer than the one before it", signals.RuleEventOrder, "time", anyRow,
			with(eventsBase, func(f *signals.Frame) {
				row := rowWithoutLast(f, 1)
				f.Fields[eventsTime].Times[row] = eventKey(f, row-1) + 1
			})),
		fieldRule("an event with no id", signals.RuleEventID, "id", 3, with(eventsBase, func(f *signals.Frame) {
			ids := stringsOfField(&f.Fields[eventsID], f.Rows)
			ids[3] = ""
			setStrings(&f.Fields[eventsID], ids...)
		})),
		fieldRule("two events of one id", signals.RuleEventID, "id", 4, with(eventsBase, func(f *signals.Frame) {
			ids := stringsOfField(&f.Fields[eventsID], f.Rows)
			ids[4] = ids[2]
			setStrings(&f.Fields[eventsID], ids...)
		})),
		fieldRule("an event of count 0", signals.RuleEventCount, "count", anyRow, with(eventsBase, func(f *signals.Frame) {
			count := &f.Fields[eventsCount]
			count.Ints[firstValid(count)] = 0
		})),
	}
}

// eventKey returns the time that event row is ordered by: the last occurrence, or the first where there is no last.
func eventKey(f *signals.Frame, row int) int64 {
	if f.Fields[eventsLast].IsNull(row) {
		return f.Fields[eventsTime].Times[row]
	}
	return f.Fields[eventsLast].Times[row]
}

// rowWithoutLast returns the first row from from on that has no last occurrence, and so is ordered by its time.
func rowWithoutLast(f *signals.Frame, from int) int {
	for row := from; row < f.Rows; row++ {
		if f.Fields[eventsLast].IsNull(row) {
			return row
		}
	}
	panic("the fixture has no such row")
}

// firstValid returns the first row of a field that has a value.
func firstValid(f *signals.Field) int {
	for row := 0; ; row++ {
		if !f.IsNull(row) {
			return row
		}
	}
}

func TestEachRuleOfEveryFrame(t *testing.T) {
	runCases(t, metaCases())
	runCases(t, capsOfAFrame())
	runCases(t, fieldCases())
	runCases(t, labelCases())
	runCases(t, valueCases())
	runCases(t, tableCases())
}

func metaCases() []ruleCase {
	long := strings.Repeat("a", signals.MaxIDBytes+1)
	failed := func(testing.TB) signals.Frame {
		return signals.NoData(signals.KindSeries, signals.StatusFailed, "the source failed")
	}
	meta := func(name string, rule signals.Rule, base frameFn, change func(*signals.Meta)) ruleCase {
		return frameRule(name, rule, with(base, func(f *signals.Frame) { change(&f.Meta) }))
	}
	return []ruleCase{
		meta("a version that is not read", signals.RuleVersion, gridBase, func(m *signals.Meta) { m.Version.Major = 2 }),
		meta("a version of another minor", signals.RuleVersion, gridBase, func(m *signals.Meta) { m.Version.Minor = 1 }),
		meta("no version", signals.RuleVersion, gridBase, func(m *signals.Meta) { m.Version = signals.Version{} }),
		meta("a kind that is not one", signals.RuleKind, gridBase, func(m *signals.Meta) { m.Kind = "traces" }),
		meta("no kind", signals.RuleKind, gridBase, func(m *signals.Meta) { m.Kind = "" }),
		meta("a status that is not one", signals.RuleStatus, gridBase, func(m *signals.Meta) { m.Status = "great" }),
		meta("no status", signals.RuleStatus, gridBase, func(m *signals.Meta) { m.Status = "" }),
		meta("a message on a frame that is ok", signals.RuleMessage, gridBase, func(m *signals.Meta) {
			m.Message = "fine"
		}),
		meta("a message that is too long", signals.RuleMessage, failed, func(m *signals.Meta) {
			m.Message = strings.Repeat("m", signals.MaxMessageBytes+1)
		}),
		meta("a message that is not UTF-8", signals.RuleMessage, failed, func(m *signals.Meta) { m.Message = "bad \xff" }),
		meta("an identity scope that is not one", signals.RuleIdentityScope, gridBase, func(m *signals.Meta) {
			m.IdentityScope = "uid"
		}),
		meta("an identity scope on a logs frame", signals.RuleIdentityScope, logsBase, func(m *signals.Meta) {
			m.IdentityScope = signals.ScopeName
		}),
		meta("an identity scope on an events frame", signals.RuleIdentityScope, eventsBase, func(m *signals.Meta) {
			m.IdentityScope = signals.ScopeIncarnation
		}),
		meta("source text that is too long", signals.RuleSource, gridBase, func(m *signals.Meta) {
			m.Source.ConnectionID = long
		}),
		meta("source text that is not UTF-8", signals.RuleSource, gridBase, func(m *signals.Meta) {
			m.Source.ProviderID = "\xc3\x28"
		}),
		meta("a native source of a datasource", signals.RuleSource, gridBase, func(m *signals.Meta) {
			m.Source.Native, m.Source.DatasourceUID = true, "uid"
		}),
		meta("a window on a numeric frame", signals.RuleWindow, numericBase, func(m *signals.Meta) {
			m.Window = &signals.Window{From: 1, To: 2}
		}),
		meta("a window on a logs frame", signals.RuleWindow, logsBase, func(m *signals.Meta) {
			m.Window = &signals.Window{}
		}),
		meta("a window of a negative step", signals.RuleWindow, offGridBase, func(m *signals.Meta) {
			m.Window = &signals.Window{From: 1, To: 2, Step: -1}
		}),
		meta("a window that goes backward", signals.RuleWindow, offGridBase, func(m *signals.Meta) {
			m.Window = &signals.Window{From: 3, To: 2}
		}),
		meta("a window beyond the range", signals.RuleWindow, offGridBase, func(m *signals.Meta) {
			m.Window = &signals.Window{From: 0, To: signals.MaxSafeInt + 1}
		}),
		meta("an observed time on a numeric frame", signals.RuleObservedAt, numericBase, func(m *signals.Meta) {
			m.ObservedAt = new(int64(1))
		}),
		meta("an observed time beyond the range", signals.RuleObservedAt, gridBase, func(m *signals.Meta) {
			m.ObservedAt = new(int64(signals.MaxSafeInt + 1))
		}),
		meta("truncated with no cause", signals.RuleTruncated, gridBase, func(m *signals.Meta) {
			m.Truncated.Truncated = true
		}),
		meta("a cause and not truncated", signals.RuleTruncated, gridBase, func(m *signals.Meta) {
			m.Truncated.Causes = []signals.Cause{signals.CauseRows}
		}),
		meta("a cause that is not one", signals.RuleTruncated, gridBase, func(m *signals.Meta) {
			m.Truncated = signals.Truncation{Truncated: true, Causes: []signals.Cause{"memory"}}
		}),
		meta("causes out of order", signals.RuleTruncated, gridBase, func(m *signals.Meta) {
			m.Truncated = signals.Truncation{Truncated: true, Causes: []signals.Cause{signals.CauseUTF8, signals.CauseRows}}
		}),
		meta("a cause twice", signals.RuleTruncated, gridBase, func(m *signals.Meta) {
			m.Truncated = signals.Truncation{Truncated: true, Causes: []signals.Cause{signals.CauseRows, signals.CauseRows}}
		}),
		meta("a stream frame checked without its session's tables", signals.RuleStream, gridBase, func(m *signals.Meta) {
			m.Seq = new(uint64(1))
		}),
	}
}

func capsOfAFrame() []ruleCase {
	return []ruleCase{
		frameRule("rows below zero", signals.RuleRows, with(gridBase, func(f *signals.Frame) { f.Rows = -1 })),
		frameRule("a frame of no data that holds rows", signals.RuleNoData, func(testing.TB) signals.Frame {
			f := signals.NoData(signals.KindSeries, signals.StatusMissing, "")
			f.Rows = 1
			return f
		}),
		frameRule("a frame of no data that holds fields", signals.RuleNoData, func(t testing.TB) signals.Frame {
			f := signals.NoData(signals.KindSeries, signals.StatusFailed, "")
			f.Fields = gridSeries(t, 2).Fields
			return f
		}),
	}
}

// fieldCase changes field i of the frame that base makes, and says which field it is in the refusal by its role.
func fieldCase(name string, rule signals.Rule, role string, base frameFn, i int, change func(*signals.Field)) ruleCase {
	return fieldRule(name, rule, role, signals.NoRow, with(base, func(f *signals.Frame) { change(&f.Fields[i]) }))
}

func fieldCases() []ruleCase {
	return []ruleCase{
		fieldCase("an empty field name", signals.RuleFieldName, "time", gridBase, seriesTime, func(f *signals.Field) {
			f.Name = ""
		}),
		fieldCase("a field name that is too long", signals.RuleFieldName, "value", gridBase, seriesValue,
			func(f *signals.Field) { f.Name = strings.Repeat("n", signals.MaxNameBytes+1) }),
		fieldCase("a field name that is not UTF-8", signals.RuleFieldName, "value", gridBase, seriesValue,
			func(f *signals.Field) { f.Name = "cpu\xff" }),
		fieldCase("two fields of one name", signals.RuleFieldName, "value", gridBase, seriesValue,
			func(f *signals.Field) { f.Name = "time" }),
		fieldCase("a display name that is too long", signals.RuleDisplay, "value", gridBase, seriesValue,
			func(f *signals.Field) { f.Display = strings.Repeat("d", signals.MaxDisplayBytes+1) }),
		fieldCase("a display name that is not UTF-8", signals.RuleDisplay, "value", gridBase, seriesValue,
			func(f *signals.Field) { f.Display = "\xfe" }),
		fieldCase("a field type that is not one", signals.RuleFieldType, "value", gridBase, seriesValue,
			func(f *signals.Field) { f.Type = "decimal" }),
		fieldCase("values of another type", signals.RuleColumn, "value", gridBase, seriesValue,
			func(f *signals.Field) { f.Ints = []int64{1} }),
		fieldCase("fewer values than rows", signals.RuleColumn, "value", gridBase, seriesValue,
			func(f *signals.Field) { f.Numbers = f.Numbers[:len(f.Numbers)-1] }),
		fieldCase("more values than rows", signals.RuleColumn, "value", gridBase, seriesValue,
			func(f *signals.Field) { f.Numbers = append(f.Numbers, 0) }),
		fieldCase("times and a grid", signals.RuleColumn, "time", offGridBase, seriesTime,
			func(f *signals.Field) { f.Grid = signals.Grid{From: 1, Step: 1} }),
		fieldCase("a grid that is not a grid", signals.RuleColumn, "value", gridBase, seriesValue,
			func(f *signals.Field) { f.Grid = signals.Grid{From: 1} }),
		fieldCase("a bit set after the last row of a bool", signals.RuleColumn, "replay", logsBase, logsReplay,
			func(f *signals.Field) { f.Bits[len(f.Bits)-1] |= 0x80 }),
		fieldCase("validity of the wrong length", signals.RuleValidity, "value", numericBase, numericValue,
			func(f *signals.Field) { f.Valid = f.Valid[:1] }),
		fieldCase("a validity bit after the last row", signals.RuleValidity, "value", numericBase, numericValue,
			func(f *signals.Field) { f.Valid[len(f.Valid)-1] |= 0x80 }),
		fieldCase("offsets that do not start at zero", signals.RuleOffsets, "body", logsBase, logsBody,
			func(f *signals.Field) { f.Offsets[0] = 1 }),
		fieldRule("offsets that go back", signals.RuleOffsets, "body", 4, with(logsBase, func(f *signals.Frame) {
			offsets := f.Fields[logsBody].Offsets
			offsets[4], offsets[5] = offsets[5], offsets[4]
		})),
		fieldCase("offsets that do not end at the end of the blob", signals.RuleOffsets, "body", logsBase, logsBody,
			func(f *signals.Field) { f.Blob = append(f.Blob, 'x') }),
		frameRule("a field too many", signals.RuleFields, with(gridBase, func(f *signals.Frame) {
			extra := f.Fields[seriesValue]
			extra.Name = "extra"
			f.Fields = append(f.Fields, extra)
		})),
		frameRule("a field too few", signals.RuleFields, with(gridBase, func(f *signals.Frame) {
			f.Fields = f.Fields[:1]
		})),
		fieldRule("fields in another order", signals.RuleFields, "time", signals.NoRow,
			with(gridBase, func(f *signals.Frame) { f.Fields[0], f.Fields[1] = f.Fields[1], f.Fields[0] })),
		fieldCase("a field that is not the kind's", signals.RuleFields, "time", gridBase, seriesTime,
			func(f *signals.Field) { f.Name = "at" }),
		fieldCase("a field of another type than the kind's", signals.RuleFields, "value", podBase, seriesValue,
			func(f *signals.Field) { f.Type, f.Ints, f.Numbers = signals.TypeInt, []int64{1, 2, 3, 4, 5}, nil }),
		fieldCase("a unit that is not in the registry", signals.RuleUnit, "value", gridBase, seriesValue,
			func(f *signals.Field) { f.Unit = "furlongs" }),
		fieldCase("no unit", signals.RuleUnit, "value", gridBase, seriesValue, func(f *signals.Field) { f.Unit = "" }),
		fieldCase("a unit on a time field", signals.RuleUnit, "time", gridBase, seriesTime,
			func(f *signals.Field) { f.Unit = unit.Seconds }),
		fieldCase("a unit that is spelled differently", signals.RuleUnit, "count", eventsBase, eventsCount,
			func(f *signals.Field) { f.Unit = "Count" }),
	}
}

func labelCases() []ruleCase {
	label := func(name string, base frameFn, i int, role string, change func(*signals.Field)) ruleCase {
		return fieldCase(name, signals.RuleLabels, role, base, i, change)
	}
	value := func(name string, change func(*signals.Field)) ruleCase {
		return label(name, gridBase, seriesValue, "value", change)
	}
	pair := []signals.Label{{Key: "k", Value: "v"}}
	return []ruleCase{
		label("labels on a field that has none", eventsBase, eventsReason, "reason",
			func(f *signals.Field) { f.Labels = pair }),
		label("labels on the value field of a numeric frame", numericBase, numericValue, "value",
			func(f *signals.Field) { f.Labels = pair }),
		value("an empty label key", func(f *signals.Field) { f.Labels[0].Key = "" }),
		value("a label key that is repeated", func(f *signals.Field) { f.Labels[1].Key = f.Labels[0].Key }),
		value("a label that is not UTF-8", func(f *signals.Field) { f.Labels[1].Value = "\xc0" }),
		value("a label key that a window refuses: __proto__", func(f *signals.Field) { f.Labels[0].Key = "__proto__" }),
		value("a label key that a window refuses: constructor", func(f *signals.Field) { f.Labels[0].Key = "constructor" }),
		value("a label key that a window refuses: prototype", func(f *signals.Field) { f.Labels[0].Key = "prototype" }),
	}
}

func valueCases() []ruleCase {
	return []ruleCase{
		fieldRule("a null in a field that has none", signals.RuleNull, "time", 2, with(offGridBase, func(f *signals.Frame) {
			valid := make([]byte, (f.Rows+7)/8)
			for i := range f.Rows {
				valid[i/8] |= 1 << (i % 8)
			}
			valid[0] &^= 1 << 2
			f.Fields[seriesTime].Valid = valid
			f.Fields[seriesTime].Times[2] = 0
		})),
		fieldRule("a null that holds a value in its place", signals.RuleNull, "value", 9,
			with(gridBase, func(f *signals.Frame) { f.Fields[seriesValue].Numbers[9] = 1 })),
		fieldRule("a null source", signals.RuleNull, "source", 4, with(logsBase, func(f *signals.Frame) {
			source := &f.Fields[logsSource]
			source.Valid = []byte{0xFF, 0xFF, 0xFF, 0x3F}
			source.Valid[0] &^= 1 << 4
			source.Refs[4] = 0
		})),
		fieldRule("a number that is NaN", signals.RuleNumber, "value", 0,
			with(gridBase, func(f *signals.Frame) { f.Fields[seriesValue].Numbers[0] = math.NaN() })),
		fieldRule("a number that is infinite", signals.RuleNumber, "value", 5,
			with(gridBase, func(f *signals.Frame) { f.Fields[seriesValue].Numbers[5] = math.Inf(-1) })),
		fieldRule("a time beyond the range", signals.RuleSafeInt, "time", 4,
			with(offGridBase, func(f *signals.Frame) { f.Fields[seriesTime].Times[4] = signals.MaxSafeInt + 1 })),
		fieldRule("a time below the range", signals.RuleSafeInt, "time", 0,
			with(offGridBase, func(f *signals.Frame) { f.Fields[seriesTime].Times[0] = -signals.MaxSafeInt - 1 })),
		fieldRule("an int beyond the range", signals.RuleSafeInt, "count", anyRow, with(eventsBase, func(f *signals.Frame) {
			count := &f.Fields[eventsCount]
			count.Ints[firstValid(count)] = signals.MaxSafeInt + 1
		})),
		fieldRule("an enum code of no word: zero", signals.RuleEnum, "origin", 1,
			with(logsBase, func(f *signals.Frame) { f.Fields[logsOrigin].Codes[1] = 0 })),
		fieldRule("an enum code of no word: past the vocabulary", signals.RuleEnum, "origin", 1,
			with(logsBase, func(f *signals.Frame) { f.Fields[logsOrigin].Codes[1] = 4 })),
		fieldRule("a severity past fatal", signals.RuleEnum, "severity", 1,
			with(logsBase, func(f *signals.Frame) { f.Fields[logsSeverity].Codes[1] = 7 })),
		fieldRule("a status of no word", signals.RuleEnum, "status", 2,
			with(numericBase, func(f *signals.Frame) { f.Fields[numericStatus].Codes[2] = 9 })),
		fieldRule("a string value that is too long", signals.RuleStringBytes, "reason", 1,
			with(eventsBase, func(f *signals.Frame) {
				reasons := stringsOfField(&f.Fields[eventsReason], f.Rows)
				reasons[1] = strings.Repeat("r", signals.MaxStringBytes+1)
				setStrings(&f.Fields[eventsReason], reasons...)
			})),
		fieldRule("an event of a subject that no table holds", signals.RuleSubjectRef, "subject", 6,
			with(eventsBase, func(f *signals.Frame) { f.Fields[eventsSubject].Refs[6] = 99 })),
		fieldRule("a numeric row of a subject that no table holds", signals.RuleSubjectRef, "subject", 3,
			with(numericBase, func(f *signals.Frame) { f.Fields[numericSubject].Refs[3] = 12 })),
	}
}

func tableCases() []ruleCase {
	connection := func(t testing.TB) signals.Frame {
		t.Helper()
		return gridSeries(t, 4)
	}
	subjects := func(name string, rule signals.Rule, row int, base frameFn, change func([]signals.SubjectEntry)) ruleCase {
		return fieldRule(name, rule, "subjects", row, with(base, func(f *signals.Frame) { change(f.Meta.Subjects) }))
	}
	sources := func(name string, rule signals.Rule, row int, change func([]signals.SourceEntry)) ruleCase {
		return fieldRule(name, rule, "sources", row, with(logsBase, func(f *signals.Frame) { change(f.Meta.Sources) }))
	}
	return []ruleCase{
		subjects("subject entries that are not numbered from 0", signals.RuleSubjectTable, 0, numericBase,
			func(e []signals.SubjectEntry) { e[0].N = 1 }),
		subjects("subject entries that skip a number", signals.RuleSubjectTable, 3, numericBase,
			func(e []signals.SubjectEntry) { e[3].N = 9 }),
		subjects("a subject entry with no plugin id", signals.RuleSubjectEntry, 2, numericBase,
			func(e []signals.SubjectEntry) { e[2].PluginID = "" }),
		subjects("a subject entry whose plugin id is not UTF-8", signals.RuleSubjectEntry, 0, connection,
			func(e []signals.SubjectEntry) { e[0].PluginID = "k8s\xff" }),
		subjects("a subject entry with no route", signals.RuleSubjectEntry, 0, connection,
			func(e []signals.SubjectEntry) { e[0].Subject.Route.Connection = "" }),
		subjects("a subject entry of a part and no resource", signals.RuleSubjectEntry, 0, connection,
			func(e []signals.SubjectEntry) { e[0].Subject.Part = &resourcev2.Part{Kind: "container", Name: "main"} }),
		subjects("a subject entry of an address that is not valid", signals.RuleSubjectEntry, 1, numericBase,
			func(e []signals.SubjectEntry) { e[1].Subject.Reference.Address.ID = "" }),
		subjects("an address key that is not the key of the address", signals.RuleAddressKey, 5, numericBase,
			func(e []signals.SubjectEntry) { e[5].AddressKey += " " }),
		subjects("no address key for an address", signals.RuleAddressKey, 0, numericBase,
			func(e []signals.SubjectEntry) { e[0].AddressKey = "" }),
		subjects("an address key for a connection", signals.RuleAddressKey, 0, connection,
			func(e []signals.SubjectEntry) { e[0].AddressKey = "[]" }),
		fieldRule("a log source table on an events frame", signals.RuleSourceTable, "sources", 0,
			with(eventsBase, func(f *signals.Frame) { f.Meta.Sources = []signals.SourceEntry{{ID: "x"}} })),
		sources("log sources that are not numbered from 0", signals.RuleSourceTable, 0,
			func(e []signals.SourceEntry) { e[0].N = 1 }),
		sources("log sources that skip a number", signals.RuleSourceTable, 1, func(e []signals.SourceEntry) { e[1].N = 5 }),
		sources("a log source with no id", signals.RuleSourceEntry, 0, func(e []signals.SourceEntry) { e[0].ID = "" }),
		sources("a log source whose id is not UTF-8", signals.RuleSourceEntry, 1,
			func(e []signals.SourceEntry) { e[1].ID = "\xff" }),
		sources("a log source of a subject that no table holds", signals.RuleSourceEntry, 1,
			func(e []signals.SourceEntry) { e[1].Subject = 4 }),
		sources("a log source label that is repeated", signals.RuleSourceEntry, 0, func(e []signals.SourceEntry) {
			e[0].Labels = []signals.Label{{Key: "a", Value: "1"}, {Key: "a", Value: "2"}}
		}),
		sources("a log source label that a window refuses", signals.RuleSourceEntry, 0, func(e []signals.SourceEntry) {
			e[0].Labels = []signals.Label{{Key: "constructor", Value: "1"}}
		}),
	}
}

func TestEveryRuleHasARow(t *testing.T) {
	covered := make(map[signals.Rule]bool)
	for _, group := range [][]ruleCase{
		seriesCases(), numericCases(), logsCases(), eventsCases(), metaCases(), capsOfAFrame(), fieldCases(),
		labelCases(), valueCases(), tableCases(), streamCases(),
	} {
		for _, tc := range group {
			covered[tc.rule] = true
		}
	}
	for _, tc := range capCases() {
		covered[tc.rule] = true
	}
	for _, rule := range providerRules() {
		covered[rule] = true
	}
	// The rule of the settings of a provider is broken by the tables of configure_test.go.
	covered[signals.RuleSetting] = true
	for _, rule := range signals.Rules() {
		if rule == signals.RuleWire {
			// Only the decoders of the wire refuse by it, and Validate never does: codec_json_test.go and
			// codec_proto_test.go have a row for each way that a decoder refuses a document or a message.
			continue
		}
		require.True(t, covered[rule], "no frame in the tables breaks the rule %s", rule)
	}
}
