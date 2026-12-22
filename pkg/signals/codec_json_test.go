package signals_test

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// jsonOf returns the window JSON of a frame, and fails the test if the encoder refuses it.
func jsonOf(t testing.TB, f signals.Frame) []byte {
	t.Helper()
	out, err := f.AppendJSON(nil)
	require.NoError(t, err)
	return out
}

// parse reads a document with the standard library, which does not know this package's format, and so is an independent
// reader of what the encoder wrote.
func parse(t testing.TB, data []byte) map[string]any {
	t.Helper()
	require.True(t, json.Valid(data), "the encoder writes JSON: %s", data)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(data, &doc))
	return doc
}

// column returns the values of the field with the name, in a document that the standard library read.
func column(t testing.TB, doc map[string]any, name, member string) []any {
	t.Helper()
	fields, ok := doc["f"].([]any)
	require.True(t, ok)
	for _, field := range fields {
		object, isObject := field.(map[string]any)
		require.True(t, isObject)
		if object["n"] == name {
			values, isArray := object[member].([]any)
			require.True(t, isArray)
			return values
		}
	}
	t.Fatalf("no field %s", name)
	return nil
}

// logsWithBodiesByHand is a logs frame of one line for each body, whose bodies are the values given, as a plugin that
// does not use the builder can make them: the codec writes and reads any string, and the log body rule is Validate's.
func logsWithBodiesByHand(t testing.TB, bodies ...string) signals.Frame {
	t.Helper()
	b := signals.NewLogs(signals.LogsSpec{})
	pod, err := b.AddSubject(testPlugin, clusterWide())
	require.NoError(t, err)
	source, err := b.AddSource("api-1", pod, true)
	require.NoError(t, err)
	for i := range bodies {
		b.Line(signals.Line{Source: source, Time: int64(i), Body: []byte("x")})
	}
	frame, err := b.Frame()
	require.NoError(t, err)
	setStrings(&frame.Fields[logsBody], bodies...)
	return frame
}

// A log line costs the bytes that it has: the encoder escapes the quote, the backslash and the characters below
// U+0020 and nothing else, and it replaces a byte that is not UTF-8 with U+FFFD, which it says in the truncation.
func TestAStringIsEscapedByTheRulesOfTheWindow(t *testing.T) {
	bodies := []string{
		"plain", "a \"quote\" and a \\ backslash", "lines\nand\rreturns\tand tabs", "\b\f", "\x00\x01\x1f", "<b>&</b>",
		"line\u2028separator\u2029", "caf\u00e9 \U0001F600", "\x7f", "", "ok\xff\xfe!", "\xc3", "\xf0\x9f\x98",
		"\xed\xa0\x80",
	}
	frame := logsWithBodiesByHand(t, bodies...)
	out := jsonOf(t, frame)
	doc := parse(t, out)

	for i, body := range bodies {
		want := string([]rune(body))
		require.Equal(t, want, column(t, doc, "body", "v")[i], "line %d", i)
	}
	for _, kept := range []string{"<b>&</b>", "\u2028", "\u2029", "\x7f", "caf\u00e9 \U0001F600", "\xef\xbf\xbd"} {
		require.Contains(t, string(out), kept, "a character that JSON does not need escaped is written as it is")
	}
	escapes := []string{`\"quote\"`, `\\ backslash`, `\n`, `\r`, `\t`, `\b`, `\f`, `\u0000`, `\u0001`, `\u001f`}
	for _, escaped := range escapes {
		require.Contains(t, string(out), escaped)
	}
	for _, never := range []string{`\u003c`, `\u0026`, `\u2028`, `\/`, `\u007f`} {
		require.NotContains(t, string(out), never)
	}
	meta, ok := doc["m"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, map[string]any{"truncated": true, "causes": []any{"utf8"}}, meta["truncated"])
	require.Empty(t, frame.Meta.Truncated.Causes, "the frame that was encoded is as it was")
}

func TestTheEncoderSaysNothingOfTruncationForAFrameThatIsNot(t *testing.T) {
	require.NotContains(t, string(jsonOf(t, logsFrameWithoutInvalidText(t))), "truncated")
	require.Contains(t, string(jsonOf(t, goldenTruncated(t))),
		`"truncated":{"truncated":true,"causes":["rows","bytes","budget","utf8","clockSkew"]}`)
}

func logsFrameWithoutInvalidText(t testing.TB) signals.Frame { return logsFrame(t, 12) }

// A cause that the frame already has is not added again.
func TestTheCauseUTF8IsAddedOnce(t *testing.T) {
	b := signals.NewLogs(signals.LogsSpec{})
	pod, _ := b.AddSubject(testPlugin, clusterWide())
	source, _ := b.AddSource("a\xff", pod, true)
	b.Line(signals.Line{Source: source, Body: []byte("x\xff")})
	frame, err := b.Frame()
	require.NoError(t, err)
	require.Equal(t, []signals.Cause{signals.CauseUTF8}, frame.Meta.Truncated.Causes, "the builder repaired the source")
	require.Contains(t, string(jsonOf(t, frame)), `"causes":["utf8"]}`)
}

func TestNumbersAreWrittenAsShortAsTheyCanBe(t *testing.T) {
	for _, tc := range []struct {
		x    float64
		text string
	}{
		{0, "0"}, {math.Copysign(0, -1), "-0"}, {1, "1"}, {-1, "-1"}, {0.1, "0.1"}, {1.5, "1.5"}, {0.25, "0.25"},
		{100000, "100000"}, {1234567, "1234567"}, {134217728, "134217728"}, {1.5e9, "1500000000"},
		{123456789.125, "123456789.125"}, {0.000001, "0.000001"}, {0.0001234, "0.0001234"}, {1e-7, "1e-7"},
		{1.5e-9, "1.5e-9"}, {1e-10, "1e-10"}, {1e-100, "1e-100"},
		{1e20, "100000000000000000000"}, {1e21, "1e+21"}, {1.5e300, "1.5e+300"}, {math.MaxFloat64, "1.7976931348623157e+308"},
		{math.SmallestNonzeroFloat64, "5e-324"},
	} {
		b := signals.NewSeries(signals.SeriesSpec{Signal: "x"})
		_, err := b.AddSubject(testPlugin, clusterWide())
		require.NoError(t, err)
		b.Point(1, tc.x)
		frame, err := b.Frame()
		require.NoError(t, err)
		got := column(t, parse(t, jsonOf(t, frame)), "x", "v")
		require.Len(t, got, 1)
		out := string(jsonOf(t, frame))
		require.Contains(t, out, `"v":[`+tc.text+`]`, "the text of %v", tc.x)
		back, err := strconv.ParseFloat(tc.text, 64)
		require.NoError(t, err)
		require.Equal(t, math.Float64bits(tc.x), math.Float64bits(back), "%s reads back to the number", tc.text)
	}
}

// JSON cannot say a number that is not finite, and a window cannot hold an int that is not exact. The encoder refuses
// both with an error and returns what it was given: nothing is turned into a string and nothing is written half.
func TestTheEncoderRefusesWhatJSONCannotSay(t *testing.T) {
	const beyond = signals.MaxSafeInt + 1
	for _, tc := range []struct {
		name   string
		rule   signals.Rule
		field  string
		frame  func(testing.TB) signals.Frame
		change func(f *signals.Frame)
	}{
		{"NaN", signals.RuleNumber, "value", gridBase, func(f *signals.Frame) {
			f.Fields[seriesValue].Numbers[0] = math.NaN()
		}},
		{"infinity", signals.RuleNumber, "value", gridBase, func(f *signals.Frame) {
			f.Fields[seriesValue].Numbers[1] = math.Inf(1)
		}},
		{"minus infinity", signals.RuleNumber, "value", offGridBase, func(f *signals.Frame) {
			f.Fields[seriesValue].Numbers[0] = math.Inf(-1)
		}},
		{"a time beyond the range", signals.RuleSafeInt, "time", logsBase, func(f *signals.Frame) {
			f.Fields[logsTime].Times[0] = beyond
		}},
		{"times further apart than the range", signals.RuleSafeInt, "time", logsBase, func(f *signals.Frame) {
			f.Fields[logsTime].Times[0], f.Fields[logsTime].Times[1] = -signals.MaxSafeInt, signals.MaxSafeInt
		}},
		{"an int beyond the range", signals.RuleSafeInt, "count", eventsBase, func(f *signals.Frame) {
			f.Fields[eventsCount].Ints[firstValid(&f.Fields[eventsCount])] = beyond
		}},
		{"a grid beyond the range", signals.RuleSafeInt, "time", gridBase, func(f *signals.Frame) {
			f.Fields[seriesTime].Grid.From = beyond
		}},
		{"a step beyond the range", signals.RuleSafeInt, "time", gridBase, func(f *signals.Frame) {
			f.Fields[seriesTime].Grid.Step = beyond
		}},
		{"a window beyond the range", signals.RuleWindow, "", gridBase, func(f *signals.Frame) { f.Meta.Window.To = beyond }},
		{"an observed time beyond the range", signals.RuleObservedAt, "", gridBase, func(f *signals.Frame) {
			observed := int64(beyond)
			f.Meta.ObservedAt = &observed
		}},
		{"a sequence number beyond the range", signals.RuleSafeInt, "", gridBase, func(f *signals.Frame) {
			seq := uint64(beyond)
			f.Meta.Seq = &seq
		}},
		{"a count of rows below zero", signals.RuleRows, "", gridBase, func(f *signals.Frame) { f.Rows = -1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frame := tc.frame(t)
			tc.change(&frame)
			prefix := []byte("keep")
			out, err := frame.AppendJSON(prefix)
			refusal := requireRefusal(t, err, tc.rule)
			require.Equal(t, tc.field, refusal.Field)
			require.Equal(t, "keep", string(out), "what the encoder was given is returned as it was")
		})
	}
}

func TestAppendJSONAppendsToWhatItIsGiven(t *testing.T) {
	frame := gridBase(t)
	whole := jsonOf(t, frame)
	out, err := frame.AppendJSON([]byte("prefix:"))
	require.NoError(t, err)
	require.Equal(t, "prefix:"+string(whole), string(out))
}

// The times of a column that is not on a grid are steps from the time of the row that had a value before it, and a row
// that has none is null and is skipped, so a gap costs a null and not a jump.
func TestTheStepsOfATimeColumnSkipTheRowsThatHaveNoValue(t *testing.T) {
	b := signals.NewEvents(signals.EventsSpec{})
	pod, err := b.AddSubject(testPlugin, clusterWide())
	require.NoError(t, err)
	// The events are newest first by their last time, or by their first where there is no last, so the event that has none
	// comes between two that have one.
	events := []signals.Event{{Time: 1, Last: 1250}, {Time: 1280}, {Time: 1, Last: 1300}, {Time: 1, Last: 1000}}
	for i, event := range events {
		event.Severity, event.Reason, event.Message, event.Subject, event.ID = "info", "r", "m", pod, "e"+strconv.Itoa(i)
		b.Event(event)
	}
	frame, err := b.Frame()
	require.NoError(t, err)
	last := column(t, parse(t, jsonOf(t, frame)), "last", "d")
	require.Equal(t, []any{1300.0, nil, -50.0, -250.0}, last, "steps from the last row that had a value, or null")
}

func TestEveryKindRoundTripsThroughBothWires(t *testing.T) {
	frames := kinds(t)
	frames["series-off-grid"] = irregularSeries(t, 40)
	frames["series-of-a-resource"] = podSeries(t, 12)
	frames["numeric-256"] = numericFrame(t, signals.MaxSubjects)
	for name, frame := range frames {
		t.Run(string(name), func(t *testing.T) {
			require.NoError(t, frame.Validate(nil))
			back, err := signals.FromProto(freshMessage(t, frame))
			require.NoError(t, err)
			require.Equal(t, frame, back)
			require.NoError(t, back.Validate(nil))

			window, err := signals.FromJSON(jsonOf(t, frame))
			require.NoError(t, err)
			require.Equal(t, frame, window)
			require.NoError(t, window.Validate(nil))
		})
	}
}

// The encoder allocates for the bytes that it writes and for nothing that depends on the rows: into a buffer that is
// big enough it allocates the same at 100 points and at 10,000.
func TestTheEncoderAllocatesNothingForARow(t *testing.T) {
	encode := func(rows int) int {
		frame := gridSeries(t, rows)
		buffer := make([]byte, 0, len(jsonOf(t, frame)))
		return allocs(func() {
			if _, err := frame.AppendJSON(buffer); err != nil {
				t.Fatal(err)
			}
		})
	}
	short, long := encode(100), encode(signals.MaxPoints)
	require.Equal(t, short, long)
	require.LessOrEqual(t, long, 4, "the encoder holds its state on the stack")
	t.Logf("encoding a series into a buffer that is big enough: %d allocations at any length", long)
}

const seriesDocument = `{"k":"series","v":[1,0],"r":3,"f":[{"n":"time","t":"time","g":[1000,10]},` +
	`{"n":"cpu","t":"number","u":"cores","v":[1,null,2.5]}],"m":{"status":"ok","subjects":[{"n":0,"pluginId":"p",` +
	`"route":{"connection":"c"}}],"window":{"from":1000,"to":1020,"step":10}}}`

// jsonCase changes a document that is valid, in one place, and says what the decoder must refuse it by.
type jsonCase struct {
	name     string
	old, new string
	rule     signals.Rule
}

func jsonCases() []jsonCase {
	wire := signals.RuleWire
	return []jsonCase{
		{"text after the frame", `}}}`, `}}}x`, wire},
		{"a second document", `}}}`, `}}}{}`, wire},
		{"a member that a frame does not have", `"r":3,`, `"r":3,"x":1,`, wire},
		{"a member that a field does not have", `"u":"cores"`, `"u":"cores","z":1`, wire},
		{"a member that the meta does not have", `"status":"ok"`, `"status":"ok","z":1`, wire},
		{"a member of a subject that no subject has", `"pluginId":"p"`, `"pluginId":"p","z":1`, wire},
		{"a member twice in a frame", `"k":"series",`, `"k":"series","k":"series",`, wire},
		{"a member twice in a field", `"n":"cpu",`, `"n":"cpu","n":"cpu",`, wire},
		{"a name that has an escape", `"k":`, `"\u006b":`, wire},
		{"no rows", `"r":3,`, ``, wire},
		{"fields before the rows", `"r":3,"f":`, `"f":`, wire},
		{"a field without its type before the column", `"n":"cpu","t":"number","u":"cores"`, `"n":"cpu","u":"cores"`, wire},
		{"a kind that is not one", `"k":"series"`, `"k":"traces"`, signals.RuleKind},
		{"a status that is not one", `"status":"ok"`, `"status":"great"`, signals.RuleStatus},
		{"no status", `"status":"ok",`, ``, wire},
		{"an identity scope that is not one", `"status":"ok"`, `"status":"ok","identityScope":"moon"`,
			signals.RuleIdentityScope},
		{"a cause that is not one", `"status":"ok"`, `"status":"ok","truncated":{"truncated":true,"causes":["moon"]}`,
			signals.RuleTruncated},
		{"too many causes", `"status":"ok"`,
			`"status":"ok","truncated":{"truncated":true,"causes":["rows","rows","rows","rows","rows","rows"]}`,
			signals.RuleTruncated},
		{"a truncation that has no flag", `"status":"ok"`, `"status":"ok","truncated":{"causes":[]}`, wire},
		{"a field type that is not one", `"t":"number"`, `"t":"decimal"`, signals.RuleFieldType},
		{"a column that its type does not have", `"v":[1,null,2.5]`, `"d":[1,null,2.5]`, wire},
		{"a grid on a number", `"v":[1,null,2.5]`, `"g":[1,1]`, wire},
		{"values of a time", `"g":[1000,10]`, `"v":[1000,10,1]`, wire},
		{"a grid with no step above zero", `"g":[1000,10]`, `"g":[1000,0]`, signals.RuleGrid},
		{"a grid of one number", `"g":[1000,10]`, `"g":[1000]`, signals.RuleGrid},
		{"a grid of three numbers", `"g":[1000,10]`, `"g":[1000,10,1]`, signals.RuleGrid},
		{"a grid with a null", `"g":[1000,10]`, `"g":[1000,null]`, wire},
		{"no column", `,"v":[1,null,2.5]`, ``, wire},
		{"a window that has no end", `"window":{"from":1000,"to":1020,"step":10}`, `"window":{"from":1000}`, wire},
		{"an entry of the subject table with no route", `,"route":{"connection":"c"}`, ``, wire},
		{"a version of three numbers", `"v":[1,0]`, `"v":[1,0,0]`, wire},
		{"a version below zero", `"v":[1,0]`, `"v":[-1,0]`, signals.RuleVersion},
		{"a version that is not an array", `"v":[1,0]`, `"v":1`, wire},
		{"rows beyond the cap of the kind", `"r":3`, `"r":10001`, signals.RuleRows},
		{"rows below zero", `"r":3`, `"r":-1`, signals.RuleRows},
		{"2^31 rows", `"r":3`, `"r":2147483648`, signals.RuleRows},
		{"rows that are not an int", `"r":3`, `"r":3.5`, wire},
		{"rows by the digits of no int", `"r":3`, `"r":123456789012345678`, signals.RuleSafeInt},
		{"a column that is short", `[1,null,2.5]`, `[1,null]`, signals.RuleColumn},
		{"a column that is long", `[1,null,2.5]`, `[1,null,2.5,3]`, signals.RuleColumn},
		{"rows that the column cannot hold", `"r":3`, `"r":10000`, signals.RuleColumn},
		{"a number with a leading zero", `2.5]`, `02.5]`, wire},
		{"a number with no digits after its point", `2.5]`, `2.]`, wire},
		{"a number with no digits before its point", `2.5]`, `.5]`, wire},
		{"a number with a plus", `2.5]`, `+2.5]`, wire},
		{"a number with an exponent that has no digits", `2.5]`, `2e]`, wire},
		{"a number with two minus signs", `2.5]`, `--2.5]`, wire},
		{"a number in hexadecimal", `2.5]`, `0x10]`, wire},
		{"NaN", `2.5]`, `NaN]`, wire},
		{"infinity", `2.5]`, `Infinity]`, wire},
		{"a number beyond a float64", `2.5]`, `1e999]`, signals.RuleNumber},
		{"a string where a number goes", `2.5]`, `"2.5"]`, wire},
		{"true where a number goes", `2.5]`, `true]`, wire},
		{"nul", `null,`, `nul,`, wire},
		{"a string that does not end", `"cpu"`, `"cpu`, wire},
		{"a string with an escape that JSON does not have", `"cpu"`, `"c\xpu"`, wire},
		{"a string with a short unicode escape", `"cpu"`, `"c\u12"`, wire},
		{"a string with a digit that is not hexadecimal", `"cpu"`, `"c\u12gz"`, wire},
		{"a surrogate that has no partner", `"cpu"`, `"c\ud800"`, wire},
		{"a second surrogate that is not one", `"cpu"`, `"c\ud800\u0041"`, wire},
		{"a surrogate that comes alone second", `"cpu"`, `"c\udc00"`, wire},
		{"a control character in a string", `"cpu"`, "\"c\npu\"", wire},
		{"a comma that is not followed", `"v":[1,0],`, `"v":[1,0],,`, wire},
		{"a trailing comma", `"r":3,`, `"r":3,,`, wire},
		{"a colon that is missing", `"r":3`, `"r" 3`, wire},
		{"a byte order mark", `{"k"`, "\ufeff{\"k\"", wire},
		{"bytes that are not UTF-8", `"cpu"`, "\"c\xffpu\"", wire},
	}
}

func TestFromJSONRefusesWhatADocumentMustNotHold(t *testing.T) {
	frame, err := signals.FromJSON([]byte(seriesDocument))
	require.NoError(t, err)
	require.NoError(t, frame.Validate(nil), "the document that the cases change is valid")
	for _, tc := range jsonCases() {
		t.Run(tc.name, func(t *testing.T) {
			require.Contains(t, seriesDocument, tc.old, "the case changes a place that the document has")
			document := strings.Replace(seriesDocument, tc.old, tc.new, 1)
			_, decodeErr := signals.FromJSON([]byte(document))
			refusal := requireRefusal(t, decodeErr, tc.rule)
			require.NotEmpty(t, refusal.Detail)
			if tc.rule == signals.RuleWire {
				require.Contains(t, refusal.Detail, "at byte", "a refusal of a document says where")
			}
		})
	}
}

// repeated returns the text of n elements of a list, as the format gives one, with a comma between them.
func repeated(n int, element func(i int) string) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = element(i)
	}
	return strings.Join(parts, ",")
}

// A table, the labels of a field or of a log source and the fields of a frame are read up to their caps and no
// further: one more is refused where it is read, before the list is made, and a list of exactly the cap is read.
func TestFromJSONReadsListsUpToTheirCapsAndNoFurther(t *testing.T) {
	entry := func(i int) string { return `{"n":` + strconv.Itoa(i) + `,"route":{"connection":"c"}}` }
	source := func(i int) string { return `{"n":` + strconv.Itoa(i) + `,"id":"s","subject":0}` }
	pair := func(int) string { return `["a","b"]` }
	field := func(int) string { return `{"n":"a","t":"bool","v":[]}` }
	document := func(fields, meta string) []byte {
		return []byte(`{"k":"logs","v":[1,0],"r":0,"f":[` + fields + `],"m":{"status":"ok"` + meta + `}}`)
	}
	for _, tc := range []struct {
		name   string
		fields string
		meta   string
		rule   signals.Rule
		kept   func(f signals.Frame) int
	}{
		{"subjects", "", `,"subjects":[` + repeated(signals.MaxTableEntries, entry) + `]`, "",
			func(f signals.Frame) int { return len(f.Meta.Subjects) }},
		{"one subject too many", "", `,"subjects":[` + repeated(signals.MaxTableEntries+1, entry) + `]`,
			signals.RuleTableSize, nil},
		{"log sources", "", `,"sources":[` + repeated(signals.MaxTableEntries, source) + `]`, "",
			func(f signals.Frame) int { return len(f.Meta.Sources) }},
		{"one log source too many", "", `,"sources":[` + repeated(signals.MaxTableEntries+1, source) + `]`,
			signals.RuleTableSize, nil},
		{"labels of a log source", "", `,"sources":[{"n":0,"id":"s","subject":0,"labels":[` +
			repeated(signals.MaxLabels, pair) + `]}]`, "", func(f signals.Frame) int { return len(f.Meta.Sources[0].Labels) }},
		{"one label of a log source too many", "", `,"sources":[{"n":0,"id":"s","subject":0,"labels":[` +
			repeated(signals.MaxLabels+1, pair) + `]}]`, signals.RuleSourceEntry, nil},
		{"labels of a field", `{"n":"a","t":"number","l":[` + repeated(signals.MaxLabels, pair) + `],"v":[]}`, "", "",
			func(f signals.Frame) int { return len(f.Fields[0].Labels) }},
		{"one label of a field too many", `{"n":"a","t":"number","l":[` + repeated(signals.MaxLabels+1, pair) + `],"v":[]}`,
			"", signals.RuleLabels, nil},
		{"fields", repeated(9, field), "", "", func(f signals.Frame) int { return len(f.Fields) }},
		{"one field too many", repeated(10, field), "", signals.RuleFields, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frame, err := signals.FromJSON(document(tc.fields, tc.meta))
			if tc.rule != "" {
				requireRule(t, err, tc.rule)
				return
			}
			require.NoError(t, err)
			require.Positive(t, tc.kept(frame))
		})
	}
}

func TestFromProtoReadsATableOfExactlyItsCap(t *testing.T) {
	msg := &signalspb.Frame{
		Kind: signalspb.Kind_KIND_LOGS, VersionMajor: 1, Status: signalspb.Status_STATUS_OK,
		Subjects: make([]*signalspb.SubjectEntry, signals.MaxTableEntries),
		Sources:  make([]*signalspb.SourceEntry, signals.MaxTableEntries),
	}
	frame, err := signals.FromProto(msg)
	require.NoError(t, err)
	require.Len(t, frame.Meta.Subjects, signals.MaxTableEntries)
	require.Len(t, frame.Meta.Sources, signals.MaxTableEntries)
}

func TestFromJSONRefusesADocumentThatEndsAnywhere(t *testing.T) {
	documents := []string{seriesDocument, string(jsonOf(t, logsFrame(t, 12))), string(jsonOf(t, numericFrame(t, 5)))}
	for _, document := range documents {
		for end := range len(document) {
			_, err := signals.FromJSON([]byte(document[:end]))
			var refusal *signals.Error
			require.ErrorAs(t, err, &refusal, "the document ends at byte %d", end)
		}
	}
}

func TestFromJSONRefusesAnythingButADocument(t *testing.T) {
	notFrames := []string{"", " ", "null", "[]", "{}", `"frame"`, "1", `{"k":"series"}`, strings.Repeat("[", 10_000)}
	for _, document := range notFrames {
		_, err := signals.FromJSON([]byte(document))
		requireRule(t, err, signals.RuleWire)
	}
	_, err := signals.FromJSON([]byte("{" + strings.Repeat(`"k":`, 1000)))
	var refusal *signals.Error
	require.ErrorAs(t, err, &refusal)
}

// A document says how many rows it has before it holds them, and a decoder must not believe it: a document that claims
// 10,000 rows for a column that holds one is refused before the column is made.
func TestADocumentThatClaimsMoreRowsThanItHoldsCostsNothing(t *testing.T) {
	document := []byte(`{"k":"series","v":[1,0],"r":10000,"f":[{"n":"time","t":"time","g":[1,1]},` +
		`{"n":"cpu","t":"number","v":[1]}],"m":{"status":"ok"}}`)
	var err error
	bytes := leastAllocatedBytes(func() { _, err = signals.FromJSON(document) })
	requireRule(t, err, signals.RuleColumn)
	require.Less(t, bytes, uint64(8<<10), "the column of 10,000 numbers, 80 KB, is not made")
}

func TestStringsOfAnyLengthAndEscapesDecodeToTheBytesThatWereWritten(t *testing.T) {
	bodies := []string{
		"", "a", strings.Repeat("x", 70_000), "\"\\\n\r\t\b\f\x00\x1f", "caf\u00e9 \U0001F600 \u2028",
		strings.Repeat("\u00e9", 5000),
	}
	frame := logsWithBodiesByHand(t, bodies...)
	back, err := signals.FromJSON(jsonOf(t, frame))
	require.NoError(t, err)
	require.Equal(t, bodies, stringsOfField(&back.Fields[logsBody], back.Rows))

	escaped := `{"k":"logs","v":[1,0],"r":1,"f":[{"n":"time","t":"time","d":[0]},` +
		`{"n":"body","t":"string","v":["\u00e9\ud83d\ude00\/\u0041"]},` +
		`{"n":"severity","t":"enum","v":[null]},{"n":"source","t":"source","v":[0]},{"n":"origin","t":"enum","v":[1]},` +
		`{"n":"replay","t":"bool","v":[true]}],"m":{"status":"ok"}}`
	decoded, err := signals.FromJSON([]byte(escaped))
	require.NoError(t, err)
	require.Equal(t, []string{"\u00e9\U0001F600/A"}, stringsOfField(&decoded.Fields[logsBody], 1))
}
