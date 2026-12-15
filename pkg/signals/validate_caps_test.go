package signals_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// capCase is a cap of limits.go, a frame that holds exactly what it allows and is valid, and a frame that holds one
// more and breaks that cap and no other.
type capCase struct {
	constant string
	rule     signals.Rule
	field    string
	atCap    func(testing.TB) signals.Frame
	overCap  func(testing.TB) signals.Frame
}

// notAFrameRule lists the constants of limits.go that no one frame can break, and why. A cap that is checked by a frame
// has a row in capCases instead.
func notAFrameRule() map[string]string {
	return map[string]string{
		"MaxSignals":          "a response has many frames, and admission counts them",
		"MaxSeriesPerSubject": "the series of a subject are many frames, and admission counts them",
		"MaxClockSkew":        "it is compared with the host's clock, which Validate has no use of",
	}
}

// labelSet returns count labels with keys of keyBytes bytes and values of valueBytes bytes.
func labelSet(count, keyBytes, valueBytes int) []signals.Label {
	labels := make([]signals.Label, count)
	for i := range labels {
		key := strconv.Itoa(i)
		labels[i] = signals.Label{
			Key:   strings.Repeat("k", keyBytes-len(key)) + key,
			Value: strings.Repeat("v", valueBytes),
		}
	}
	return labels
}

// seriesOf returns a series on a grid, with the labels and the name, which the builder accepts.
func seriesOf(name string, labels []signals.Label) func(testing.TB) signals.Frame {
	return func(t testing.TB) signals.Frame {
		t.Helper()
		spec := signals.SeriesSpec{Signal: name, Labels: labels}
		b := signals.NewGridSeries(spec, signals.Grid{From: testStart, Step: testStep})
		_, err := b.AddSubject(testPlugin, clusterWide())
		require.NoError(t, err)
		b.Point(1)
		frame, err := b.Frame()
		return mustFrame(t, frame, err)
	}
}

// logsOfSource returns a logs frame of one source that has the labels and the id.
func logsOfSource(id string, labels []signals.Label) func(testing.TB) signals.Frame {
	return func(t testing.TB) signals.Frame {
		t.Helper()
		b := signals.NewLogs(signals.LogsSpec{})
		pod, err := b.AddSubject(testPlugin, resource("api-1"))
		require.NoError(t, err)
		source, err := b.AddSource(id, pod, true, labels...)
		require.NoError(t, err)
		b.Line(signals.Line{Source: source, Body: []byte("one")})
		frame, err := b.Frame()
		return mustFrame(t, frame, err)
	}
}

// logsOfBody returns a logs frame of one line whose body is as long as given.
func logsOfBody(length int) func(testing.TB) signals.Frame {
	return func(t testing.TB) signals.Frame {
		f := logsFrame(t, 1)
		setStrings(&f.Fields[1], strings.Repeat("b", length))
		return f
	}
}

// logsOfSize returns a logs frame of four lines that holds exactly size bytes, by the length of the last body.
func logsOfSize(size int) func(testing.TB) signals.Frame {
	return func(t testing.TB) signals.Frame {
		f := logsFrame(t, 4)
		big := strings.Repeat("b", signals.MaxLogBodyBytes)
		setStrings(&f.Fields[1], big, big, big, "")
		deficit := size - f.Size()
		require.GreaterOrEqual(t, deficit, 0)
		require.LessOrEqual(t, deficit, signals.MaxLogBodyBytes, "the last body must fit its own cap")
		setStrings(&f.Fields[1], big, big, big, strings.Repeat("b", deficit))
		require.Equal(t, size, f.Size())
		return f
	}
}

// numericOfRows, seriesOfRows and logsOfRows return a frame of the kind with rows rows. The builder holds the cap on
// rows, so a frame past it is a frame at the cap that has its columns grown.
func numericOfRows(rows int) func(testing.TB) signals.Frame {
	return func(t testing.TB) signals.Frame { return rowsOf(numericFrame(t, signals.MaxSubjects), rows) }
}

func seriesOfRows(rows int) func(testing.TB) signals.Frame {
	return func(t testing.TB) signals.Frame { return rowsOf(podSeries(t, signals.MaxPoints), rows) }
}

func logsOfRows(rows int) func(testing.TB) signals.Frame {
	return func(t testing.TB) signals.Frame { return rowsOf(logsFrame(t, signals.MaxRows), rows) }
}

// rowsOf returns the frame as it is, or with its columns grown when rows is past its rows.
func rowsOf(f signals.Frame, rows int) signals.Frame {
	if rows <= f.Rows {
		return f
	}
	return padRows(f, rows)
}

// eventsOfSubjects returns an events frame whose subject table has count entries.
func eventsOfSubjects(count int) func(testing.TB) signals.Frame {
	return func(t testing.TB) signals.Frame {
		t.Helper()
		b := signals.NewEvents(signals.EventsSpec{Rows: 1})
		var first uint32
		for i := range count {
			n, err := b.AddSubject(testPlugin, resource("pod-"+strconv.Itoa(i)))
			require.NoError(t, err)
			if i == 0 {
				first = n
			}
		}
		b.Event(signals.Event{Time: testStart, Severity: "info", Subject: first, ID: "e", Origin: "kubelet"})
		frame, err := b.Frame()
		return mustFrame(t, frame, err)
	}
}

func capCases() []capCase {
	atLabels := seriesOf("cpu", labelSet(signals.MaxLabels, 8, 8))
	atKey := seriesOf("cpu", labelSet(1, signals.MaxLabelKeyBytes, 8))
	atValue := seriesOf("cpu", labelSet(1, 8, signals.MaxLabelValueBytes))
	atName := seriesOf(strings.Repeat("n", signals.MaxNameBytes), nil)
	atSourceKey := logsOfSource("a", labelSet(1, signals.MaxSourceLabelKeyBytes, 8))
	atSourceValue := logsOfSource("a", labelSet(1, 8, signals.MaxSourceLabelValueBytes))
	atSourceID := logsOfSource(strings.Repeat("s", signals.MaxSourceIDBytes), nil)
	atReason := with(eventsBase, func(f *signals.Frame) {
		reasons := stringsOfField(&f.Fields[3], f.Rows)
		reasons[1] = strings.Repeat("r", signals.MaxStringBytes)
		setStrings(&f.Fields[3], reasons...)
	})
	atMessage := func(n int) func(testing.TB) signals.Frame {
		return func(testing.TB) signals.Frame {
			f := signals.NoData(signals.KindEvents, signals.StatusFailed, "")
			f.Meta.Message = strings.Repeat("m", n)
			return f
		}
	}
	atDisplay := with(gridBase, func(f *signals.Frame) {
		f.Fields[1].Display = strings.Repeat("d", signals.MaxDisplayBytes)
	})
	atSource := with(gridBase, func(f *signals.Frame) { f.Meta.Source.PluginID = strings.Repeat("p", signals.MaxIDBytes) })
	atTime := with(eventsBase, func(f *signals.Frame) { f.Fields[0].Times[0] = signals.MaxSafeInt })

	return []capCase{
		{"MaxLabels", signals.RuleLabels, "value", atLabels, with(atLabels, func(f *signals.Frame) {
			f.Fields[1].Labels = append(f.Fields[1].Labels, signals.Label{Key: "extra", Value: "v"})
		})},
		{"MaxLabelKeyBytes", signals.RuleLabels, "value", atKey, with(atKey, func(f *signals.Frame) {
			f.Fields[1].Labels[0].Key += "k"
		})},
		{"MaxLabelValueBytes", signals.RuleLabels, "value", atValue, with(atValue, func(f *signals.Frame) {
			f.Fields[1].Labels[0].Value += "v"
		})},
		{"MaxSourceLabelKeyBytes", signals.RuleSourceEntry, "sources", atSourceKey, with(atSourceKey, func(f *signals.Frame) {
			f.Meta.Sources[0].Labels[0].Key += "k"
		})},
		{
			"MaxSourceLabelValueBytes", signals.RuleSourceEntry, "sources", atSourceValue,
			with(atSourceValue, func(f *signals.Frame) { f.Meta.Sources[0].Labels[0].Value += "v" }),
		},
		{"MaxSourceIDBytes", signals.RuleSourceEntry, "sources", atSourceID, with(atSourceID, func(f *signals.Frame) {
			f.Meta.Sources[0].ID += "s"
		})},
		{"MaxStringBytes", signals.RuleStringBytes, "reason", atReason, with(atReason, func(f *signals.Frame) {
			reasons := stringsOfField(&f.Fields[3], f.Rows)
			reasons[1] += "r"
			setStrings(&f.Fields[3], reasons...)
		})},
		{
			"MaxLogBodyBytes", signals.RuleStringBytes, "body",
			logsOfBody(signals.MaxLogBodyBytes), logsOfBody(signals.MaxLogBodyBytes + 1),
		},
		{
			"MaxTableEntries", signals.RuleTableSize, "", eventsOfSubjects(signals.MaxTableEntries),
			with(eventsOfSubjects(signals.MaxTableEntries), func(f *signals.Frame) {
				f.Meta.Subjects = append(f.Meta.Subjects, signals.SubjectEntry{})
			}),
		},
		{
			"MaxResponseBytes", signals.RuleSize, "",
			logsOfSize(signals.MaxResponseBytes), logsOfSize(signals.MaxResponseBytes + 1),
		},
		{"MaxSubjects", signals.RuleRows, "", numericOfRows(signals.MaxSubjects), numericOfRows(signals.MaxSubjects + 1)},
		{"MaxPoints", signals.RuleRows, "", seriesOfRows(signals.MaxPoints), seriesOfRows(signals.MaxPoints + 1)},
		{"MaxRows", signals.RuleRows, "", logsOfRows(signals.MaxRows), logsOfRows(signals.MaxRows + 1)},
		{
			"MaxMessageBytes", signals.RuleMessage, "",
			atMessage(signals.MaxMessageBytes), atMessage(signals.MaxMessageBytes + 1),
		},
		{"MaxDisplayBytes", signals.RuleDisplay, "value", atDisplay, with(atDisplay, func(f *signals.Frame) {
			f.Fields[1].Display += "d"
		})},
		{"MaxNameBytes", signals.RuleFieldName, "value", atName, with(atName, func(f *signals.Frame) {
			f.Fields[1].Name += "n"
		})},
		{"MaxIDBytes", signals.RuleSource, "", atSource, with(atSource, func(f *signals.Frame) {
			f.Meta.Source.PluginID += "p"
		})},
		{"MaxSafeInt", signals.RuleSafeInt, "time", atTime, with(atTime, func(f *signals.Frame) {
			f.Fields[0].Times[0] = signals.MaxSafeInt + 1
		})},
	}
}

// A cap holds a frame that has exactly what it allows, and breaks for the frame that has one more.
func TestEachCapIsHeldAndBroken(t *testing.T) {
	for _, tc := range capCases() {
		t.Run(tc.constant, func(t *testing.T) {
			at := tc.atCap(t)
			require.NoError(t, at.Validate(nil), "a frame at the cap")
			frame := tc.overCap(t)
			refusal := requireRefusal(t, frame.Validate(nil), tc.rule)
			require.Equal(t, tc.field, refusal.Field)
		})
	}
}

// Every constant of limits.go is a row of capCases, or is listed with the reason that no one frame can break it, so a
// cap that is added there and not here fails this test.
func TestEveryCapHasARow(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "limits.go", nil, 0)
	require.NoError(t, err)
	var constants []string
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			values, isValue := spec.(*ast.ValueSpec)
			require.True(t, isValue)
			for _, name := range values.Names {
				constants = append(constants, name.Name)
			}
		}
	}
	require.NotEmpty(t, constants)
	rows := make(map[string]bool)
	for _, tc := range capCases() {
		rows[tc.constant] = true
	}
	exempt := notAFrameRule()
	for _, name := range constants {
		require.NotEqual(t, rows[name], exempt[name] != "",
			"%s is a row of capCases or is listed in notAFrameRule, and not both", name)
	}
	for name := range rows {
		require.Contains(t, constants, name, "the row for %s names no constant", name)
	}
}
