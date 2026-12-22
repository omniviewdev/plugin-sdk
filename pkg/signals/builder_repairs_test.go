package signals_test

import (
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// A repair is never silent: the frame says what was cut or changed.
func TestInvalidUTF8InATextOfTheFrameBecomesU_FFFDAndSaysSo(t *testing.T) {
	frame, err := seriesWith(func(s *signals.SeriesSpec) {
		s.Signal = "cpu\xff_usage"
		s.Display = "CPU \xc3\x28 usage"
		s.Labels = []signals.Label{{Key: "po\xfed", Value: "api-1\xff\xff"}, {Key: "ok", Value: "fine"}}
		s.Source = signals.Source{PluginID: testPlugin, ConnectionID: "prod\xc0", Native: true}
	})
	require.NoError(t, err)
	require.NoError(t, frame.Validate(nil))
	require.Equal(t, signals.Cut(signals.CauseUTF8), frame.Meta.Truncated)
	value := frame.Fields[1]
	require.Equal(t, "cpu\uFFFD_usage", value.Name, "each byte that is not part of a character becomes one U+FFFD")
	require.Equal(t, "CPU \uFFFD( usage", value.Display)
	require.Equal(t,
		[]signals.Label{{Key: "po\uFFFDd", Value: "api-1\uFFFD\uFFFD"}, {Key: "ok", Value: "fine"}}, value.Labels)
	require.Equal(t, "prod\uFFFD", frame.Meta.Source.ConnectionID)
}

func TestUTF8IsNotRepairedAndNotSaidWhenItIsFine(t *testing.T) {
	labels := []signals.Label{{Key: "pod", Value: "ünïcode ✓ 日本語"}}
	frame, err := seriesWith(func(s *signals.SeriesSpec) { s.Labels = labels })
	require.NoError(t, err)
	require.Equal(t, signals.Truncation{}, frame.Meta.Truncated)
	require.Equal(t, labels, frame.Fields[1].Labels)
}

func TestLabelsThatAreNotChangedAreNotCopied(t *testing.T) {
	labels := []signals.Label{{Key: "a", Value: "1"}, {Key: "b", Value: "2"}}
	frame, err := seriesWith(func(s *signals.SeriesSpec) { s.Labels = labels })
	require.NoError(t, err)
	require.Same(t, &labels[0], &frame.Fields[1].Labels[0])

	dirty := []signals.Label{{Key: "a", Value: "1\xff"}, {Key: "b", Value: "2"}}
	frame, err = seriesWith(func(s *signals.SeriesSpec) { s.Labels = dirty })
	require.NoError(t, err)
	require.Equal(t, "1\xff", dirty[0].Value, "the caller's labels are not changed: a repair is made on a copy")
	require.Equal(t, "1\uFFFD", frame.Fields[1].Labels[0].Value)
}

func TestADisplayNameOrAMessageOverItsCapIsCutAtACharacterWithAMarker(t *testing.T) {
	// The cap falls in the middle of the third byte of the character, so the cut goes back to its start.
	long := strings.Repeat("a", signals.MaxDisplayBytes-4) + strings.Repeat("€", 4)
	frame, err := seriesWith(func(s *signals.SeriesSpec) { s.Display = long })
	require.NoError(t, err)
	display := frame.Fields[1].Display
	require.LessOrEqual(t, len(display), signals.MaxDisplayBytes)
	require.True(t, strings.HasSuffix(display, "…"), "a cut text ends with the marker")
	require.True(t, utf8.ValidString(display), "the cut is at a character")
	require.Equal(t, strings.Repeat("a", signals.MaxDisplayBytes-4)+"…", display)
	require.Equal(t, signals.Cut(signals.CauseBytes), frame.Meta.Truncated)
	require.NoError(t, frame.Validate(nil))

	message := signals.NoData(signals.KindLogs, signals.StatusFailed, strings.Repeat("m", signals.MaxMessageBytes+10))
	require.Len(t, message.Meta.Message, signals.MaxMessageBytes)
	require.True(t, strings.HasSuffix(message.Meta.Message, "…"))
	require.Equal(t, signals.Cut(signals.CauseBytes), message.Meta.Truncated)
	require.NoError(t, message.Validate(nil))
}

func TestARowBeyondTheCapOnRowsIsNotAddedAndSaysSo(t *testing.T) {
	b := signals.NewGridSeries(signals.SeriesSpec{Signal: "cpu"}, signals.Grid{From: testStart, Step: testStep})
	_, err := b.AddSubject(testPlugin, clusterWide())
	require.NoError(t, err)
	for range signals.MaxPoints + 5 {
		b.Point(1)
	}
	frame, err := b.Frame()
	require.NoError(t, err)
	require.Equal(t, signals.MaxPoints, frame.Rows)
	require.Len(t, frame.Fields[1].Numbers, signals.MaxPoints)
	require.Equal(t, signals.Cut(signals.CauseRows), frame.Meta.Truncated)
	require.True(t, frame.Meta.Truncated.Truncated)
	require.NoError(t, frame.Validate(nil))
}

func TestTheCapOnRowsOfEveryKind(t *testing.T) {
	numeric := signals.NewNumeric(signals.NumericSpec{Signal: "cpu"})
	n, err := numeric.AddSubject(testPlugin, resource("a"))
	require.NoError(t, err)
	for range signals.MaxSubjects + 1 {
		numeric.Value(n, 1, 0)
	}
	frame, err := numeric.Frame()
	require.NoError(t, err)
	require.Equal(t, signals.MaxSubjects, frame.Rows, "a numeric frame has a row for each subject, and 256 at most")
	require.Equal(t, signals.Cut(signals.CauseRows), frame.Meta.Truncated)

	logs := signals.NewLogs(signals.LogsSpec{})
	for range signals.MaxRows + 1 {
		logs.Line(signals.Line{Body: []byte("x")})
	}
	frame, err = logs.Frame()
	require.NoError(t, err)
	require.Equal(t, signals.MaxRows, frame.Rows)
	require.Equal(t, signals.Cut(signals.CauseRows), frame.Meta.Truncated)

	events := signals.NewEvents(signals.EventsSpec{})
	for i := range signals.MaxRows + 1 {
		events.Event(signals.Event{Severity: severity.Info, ID: strconv.Itoa(i)})
	}
	frame, err = events.Frame()
	require.NoError(t, err)
	require.Equal(t, signals.MaxRows, frame.Rows)
	require.Equal(t, signals.Cut(signals.CauseRows), frame.Meta.Truncated)
}

// logsWithASource starts a logs frame that has one source, number 0, of one subject.
func logsWithASource(t testing.TB) (*signals.LogsBuilder, uint32) {
	t.Helper()
	b := signals.NewLogs(signals.LogsSpec{})
	pod, err := b.AddSubject(testPlugin, resource("api-1"))
	require.NoError(t, err)
	source, err := b.AddSource("api-1/main", pod, true)
	require.NoError(t, err)
	return b, source
}

func TestARowThatWouldTakeTheFrameBeyondTheCapOnBytesIsNotAdded(t *testing.T) {
	b, source := logsWithASource(t)
	body := []byte(strings.Repeat("b", signals.MaxLogBodyBytes))
	for range 5 {
		b.Line(signals.Line{Source: source, Body: body})
	}
	frame, err := b.Frame()
	require.NoError(t, err)
	require.Equal(t, 3, frame.Rows, "three bodies of 1 MiB fit under 4 MiB with their rows, and a fourth does not")
	require.Equal(t, signals.Cut(signals.CauseBytes), frame.Meta.Truncated)
	require.LessOrEqual(t, frame.Size(), signals.MaxResponseBytes)
	require.NoError(t, frame.Validate(nil))
}

func TestAStringValueOverItsCapIsCutAtACharacterAndSaysSo(t *testing.T) {
	// The cap falls inside a character, which is cut whole.
	long := strings.Repeat("r", signals.MaxStringBytes-4) + "日本語"
	b := signals.NewEvents(signals.EventsSpec{})
	pod, err := b.AddSubject(testPlugin, resource("api-1"))
	require.NoError(t, err)
	b.Event(signals.Event{
		Severity: severity.Warning, Reason: long, Message: long + "x", Subject: pod, ID: "e", Origin: "kubelet",
	})
	frame, err := b.Frame()
	require.NoError(t, err)
	reason := string(frame.Fields[3].Bytes(0))
	require.LessOrEqual(t, len(reason), signals.MaxStringBytes)
	require.Equal(t, strings.Repeat("r", signals.MaxStringBytes-4)+"…", reason)
	message := string(frame.Fields[4].Bytes(0))
	require.Equal(t, strings.Repeat("r", signals.MaxStringBytes-4)+"…", message)
	require.Equal(t, signals.Cut(signals.CauseBytes), frame.Meta.Truncated)
	require.NoError(t, frame.Validate(nil))
}

// A log body is held to the log body rule where the builder takes it: it keeps a tab and the colours of the list, and
// everything else that the rule names is replaced, so that the frame is one that admission accepts.
func TestALogBodyKeepsWhatTheRuleKeeps(t *testing.T) {
	body := []byte("\x1b[1;31mred\x1b[0m\ttabbed \u00e9\U0001F600 \x1b[38;5;196mx")
	b, source := logsWithASource(t)
	b.Line(signals.Line{Source: source, Body: body})
	frame, err := b.Frame()
	require.NoError(t, err)
	require.Equal(t, body, frame.Fields[1].Bytes(0))
	require.Equal(t, signals.Truncation{}, frame.Meta.Truncated, "nothing was repaired")
	require.NoError(t, frame.Validate(nil))
}

func TestALogBodyIsRepairedToTheRuleAndTheFrameSaysSo(t *testing.T) {
	b, source := logsWithASource(t)
	dirty := "\x1b[31mred\x1b[0m \xff\xfe not UTF-8 \x00 a NUL \x1b]52;c;aGk=\x07 \x1b[8mx"
	b.Line(signals.Line{Source: source, Body: []byte(dirty)})
	frame, err := b.Frame()
	require.NoError(t, err)
	require.Equal(t,
		"\x1b[31mred\x1b[0m "+logReplacement+logReplacement+" not UTF-8 "+logReplacement+" a NUL "+logReplacement+
			"]52;c;aGk="+logReplacement+" "+logReplacement+"[8mx",
		string(frame.Fields[1].Bytes(0)))
	require.Equal(t, signals.Cut(signals.CauseUTF8), frame.Meta.Truncated)
	require.NoError(t, frame.Validate(nil))
}

// A body that is cut at its cap is cut between characters and never inside a colour sequence.
func TestALogBodyIsNotCutInsideAColourSequence(t *testing.T) {
	colour := "\x1b[1;31m"
	for before := signals.MaxLogBodyBytes - len("…") - len(colour); before <= signals.MaxLogBodyBytes; before++ {
		b, source := logsWithASource(t)
		b.Line(signals.Line{Source: source, Body: []byte(strings.Repeat("a", before) + colour + "tail")})
		frame, err := b.Frame()
		require.NoError(t, err)
		body := frame.Fields[1].Bytes(0)
		require.LessOrEqual(t, len(body), signals.MaxLogBodyBytes)
		require.NoError(t, frame.Validate(nil), "%d", before)
	}
}

// A body that the rule makes three times longer is not held whole: the text is cut to the cap first.
func TestABodyThatTheRuleMakesLongerIsCutAtTheCap(t *testing.T) {
	b, source := logsWithASource(t)
	b.Line(signals.Line{Source: source, Body: []byte(strings.Repeat("\x00", signals.MaxLogBodyBytes))})
	frame, err := b.Frame()
	require.NoError(t, err)
	body := frame.Fields[1].Bytes(0)
	require.LessOrEqual(t, len(body), signals.MaxLogBodyBytes)
	require.Equal(t, signals.Cut(signals.CauseUTF8, signals.CauseBytes), frame.Meta.Truncated)
	require.NoError(t, frame.Validate(nil))
}

func TestALogBodyOverItsCapIsCut(t *testing.T) {
	long := []byte(strings.Repeat("a", signals.MaxLogBodyBytes-4) + strings.Repeat("€", 3))
	b, source := logsWithASource(t)
	b.Line(signals.Line{Source: source, Body: long})
	frame, err := b.Frame()
	require.NoError(t, err)
	body := frame.Fields[1].Bytes(0)
	require.LessOrEqual(t, len(body), signals.MaxLogBodyBytes)
	require.True(t, utf8.Valid(body[len(body)-len("…")-1:]), "the cut is at a character")
	require.True(t, strings.HasSuffix(string(body), "…"))
	require.Equal(t, signals.Cut(signals.CauseBytes), frame.Meta.Truncated)
	require.NoError(t, frame.Validate(nil))
}

func TestALogLineHasItsFieldsAsTheyWereAdded(t *testing.T) {
	b := signals.NewLogs(signals.LogsSpec{Rows: 3})
	pod, err := b.AddSubject(testPlugin, resource("api-1"))
	require.NoError(t, err)
	source, err := b.AddSource("api-1/main", pod, true, signals.Label{Key: "container", Value: "main"})
	require.NoError(t, err)
	b.Line(signals.Line{Source: source, Time: testStart, Body: []byte("one"), Severity: severity.Error})
	b.Line(signals.Line{Source: source, Body: []byte("continued"), Origin: signals.OriginPrevious, Replay: true})
	b.Line(signals.Line{Source: source, Time: testStart + 5, Body: nil, Origin: signals.OriginSystem})
	frame, err := b.Frame()
	require.NoError(t, err)
	require.NoError(t, frame.Validate(nil))
	require.Equal(t, 3, frame.Rows)

	fields := frame.Fields
	times, body, level, src, origin, replay := fields[0], fields[1], fields[2], fields[3], fields[4], fields[5]
	require.Equal(t, []int64{testStart, 0, testStart + 5}, times.Times, "a time that is zero says that the line has none")
	require.Equal(t, []string{"one", "continued", ""}, stringsOfField(&body, 3))
	require.Equal(t, []uint32{0, 3, 12, 12}, body.Offsets, "the offsets start at 0 and end at the end of the blob")
	require.Equal(t, []uint16{5}, level.Codes[:1], "a severity is its rank")
	require.Equal(t, []byte{0b001}, level.Valid)
	require.True(t, level.IsNull(1) && level.IsNull(2), "a line with no severity has a null")
	require.Equal(t, []uint32{0, 0, 0}, src.Refs)
	require.Equal(t, []uint16{1, 2, 3}, origin.Codes, "an origin that is not given is current")
	require.Equal(t, []byte{0b010}, replay.Bits)
	require.True(t, replay.Bool(1))
	require.False(t, replay.Bool(0))

	require.Equal(t, []signals.SourceEntry{{
		N: 0, ID: "api-1/main", Subject: 0, Labels: []signals.Label{{Key: "container", Value: "main"}}, TimesAreSource: true,
	}}, frame.Meta.Sources)
}

func TestALogSourceThatIsRefusedIsDroppedAndTheFrameGoesOn(t *testing.T) {
	b := signals.NewLogs(signals.LogsSpec{})
	pod, err := b.AddSubject(testPlugin, resource("api-1"))
	require.NoError(t, err)
	_, err = b.AddSource("", pod, true)
	requireRule(t, err, signals.RuleSourceEntry)
	_, err = b.AddSource(strings.Repeat("s", signals.MaxSourceIDBytes+1), pod, true)
	requireRule(t, err, signals.RuleSourceEntry)
	long := strings.Repeat("v", signals.MaxSourceLabelValueBytes+1)
	_, err = b.AddSource("api-1/main", pod, true, signals.Label{Key: "k", Value: long})
	requireRule(t, err, signals.RuleSourceEntry)
	good, err := b.AddSource("api-1/side\xff", pod, false)
	require.NoError(t, err)
	require.Zero(t, good, "a source that is refused takes no number")
	b.Line(signals.Line{Source: good, Body: []byte("x")})

	frame, err := b.Frame()
	require.NoError(t, err, "the refusals of AddSource are the caller's, and are not the frame's")
	require.Equal(t, signals.Cut(signals.CauseUTF8), frame.Meta.Truncated, "only the source that was added was repaired")
	require.Equal(t, "api-1/side\uFFFD", frame.Meta.Sources[0].ID)
	require.NoError(t, frame.Validate(nil))
}

func TestALogSourceThatIsRefusedLeavesNoCause(t *testing.T) {
	b := signals.NewLogs(signals.LogsSpec{})
	pod, err := b.AddSubject(testPlugin, resource("api-1"))
	require.NoError(t, err)
	longKey := strings.Repeat("k", signals.MaxSourceLabelKeyBytes+1)
	_, err = b.AddSource("a\xff", pod, true, signals.Label{Key: longKey, Value: "v"})
	requireRule(t, err, signals.RuleSourceEntry)
	frame, err := b.Frame()
	require.NoError(t, err)
	require.Equal(t, signals.Truncation{}, frame.Meta.Truncated,
		"nothing of the refused source is in the frame, so nothing was repaired")
}

func TestANumericRowHasAValueExactlyWhenItIsOK(t *testing.T) {
	b := signals.NewNumeric(signals.NumericSpec{Signal: "cpu_usage", Unit: unit.Cores, Rows: 4})
	var subjects [4]uint32
	for i := range subjects {
		n, err := b.AddSubject(testPlugin, resource("pod-"+strconv.Itoa(i)))
		require.NoError(t, err)
		subjects[i] = n
	}
	b.Value(subjects[0], 0.5, testStart)
	b.NoValue(subjects[1], signals.StatusDenied, 0)
	b.Value(subjects[2], 0, 0)
	b.NoValue(subjects[3], signals.StatusAmbiguous, testStart+9)
	frame, err := b.Frame()
	require.NoError(t, err)
	require.NoError(t, frame.Validate(nil))

	require.Equal(t, []uint32{0, 1, 2, 3}, frame.Fields[0].Refs)
	require.Equal(t, []float64{0.5, 0, 0, 0}, frame.Fields[1].Numbers)
	require.Equal(t, []byte{0b0101}, frame.Fields[1].Valid,
		"a value of 0 is a value, and the rows of another status have none")
	require.Equal(t, []uint16{1, 4, 1, 7}, frame.Fields[2].Codes, "a status is its position in the list of statuses")
	require.Equal(t, []int64{testStart, 0, 0, testStart + 9}, frame.Fields[3].Times)
	require.Equal(t, []byte{0b1001}, frame.Fields[3].Valid,
		"a row that says no time has a null: the host's receipt is never put there")
	require.Equal(t, unit.Cores, frame.Fields[1].Unit)
	require.Equal(t, "cpu_usage", frame.Fields[1].Name)
	require.Nil(t, frame.Fields[1].Labels, "a numeric frame's value field has no labels")
}

func TestEventsAreNewestFirstAndEventsOfOneInstantKeepTheirOrder(t *testing.T) {
	b := signals.NewEvents(signals.EventsSpec{})
	pod, err := b.AddSubject(testPlugin, resource("api-1"))
	require.NoError(t, err)
	add := func(id string, time, last int64) {
		b.Event(signals.Event{
			Time: time, Last: last, Severity: severity.Info, Reason: id, Subject: pod, ID: id, Origin: "kubelet",
		})
	}
	add("oldest", 10, 0)
	add("tie-a", 50, 0)
	add("repeated", 5, 90)
	add("tie-b", 50, 0)
	add("newest", 100, 0)
	add("tie-c", 40, 50)
	add("middle", 60, 0)
	frame, err := b.Frame()
	require.NoError(t, err)
	require.NoError(t, frame.Validate(nil))

	require.Equal(t, []string{"newest", "repeated", "middle", "tie-a", "tie-b", "tie-c", "oldest"},
		stringsOfField(&frame.Fields[7], frame.Rows), "newest by last, or by time where there is no last, and ties as added")
	require.Equal(t, stringsOfField(&frame.Fields[3], frame.Rows), stringsOfField(&frame.Fields[7], frame.Rows),
		"every column moved with its row")
	require.Equal(t, []int64{100, 5, 60, 50, 50, 40, 10}, frame.Fields[0].Times)
	require.Equal(t, []int64{0, 90, 0, 0, 0, 50, 0}, frame.Fields[1].Times)
	require.Equal(t, []byte{0b0100010}, frame.Fields[1].Valid)
}

func TestEventsThatAreInOrderAreNotMoved(t *testing.T) {
	b := signals.NewEvents(signals.EventsSpec{})
	pod, err := b.AddSubject(testPlugin, resource("api-1"))
	require.NoError(t, err)
	for i := range 5 {
		b.Event(signals.Event{
			Time: int64(100 - i), Severity: severity.Debug, Subject: pod, ID: strconv.Itoa(i), Reason: "r" + strconv.Itoa(i),
		})
	}
	frame, err := b.Frame()
	require.NoError(t, err)
	require.Equal(t, []string{"0", "1", "2", "3", "4"}, stringsOfField(&frame.Fields[7], 5))
	require.Equal(t, []int64{100, 99, 98, 97, 96}, frame.Fields[0].Times)
}

func TestAnEventHasItsFieldsAsItWasAdded(t *testing.T) {
	b := signals.NewEvents(signals.EventsSpec{Rows: 2})
	pod, err := b.AddSubject(testPlugin, resource("api-1"))
	require.NoError(t, err)
	b.Event(signals.Event{
		Time: testStart, Last: testStart + 7, Severity: severity.Warning, Reason: "BackOff", Message: "Back-off restarting",
		Subject: pod, Count: 12, ID: "uid-1", Origin: "kubelet",
	})
	b.Event(signals.Event{Time: testStart - 1, Severity: severity.Info, Subject: pod, ID: "uid-2"})
	frame, err := b.Frame()
	require.NoError(t, err)
	require.NoError(t, frame.Validate(nil))
	require.Equal(t, []uint16{4, 3}, frame.Fields[2].Codes, "a severity is its rank")
	require.Equal(t, []int64{12, 0}, frame.Fields[6].Ints)
	require.Equal(t, []byte{0b01}, frame.Fields[6].Valid,
		"an event that has no count has a null, and so has one with no last")
	require.Equal(t, unit.Count, frame.Fields[6].Unit)
	require.Equal(t, []string{"BackOff", ""}, stringsOfField(&frame.Fields[3], 2))
	require.Equal(t, []string{"kubelet", ""}, stringsOfField(&frame.Fields[8], 2))
}

func TestASubjectThatIsAddedTwiceHasOneNumber(t *testing.T) {
	b := signals.NewEvents(signals.EventsSpec{})
	pod, err := b.AddSubject(testPlugin, resource("api-1"))
	require.NoError(t, err)
	again, err := b.AddSubject(testPlugin, resource("api-1"))
	require.NoError(t, err)
	require.Equal(t, pod, again)

	otherPod, err := b.AddSubject(testPlugin, resource("api-2"))
	require.NoError(t, err)
	byPlugin, err := b.AddSubject("another-plugin", resource("api-1"))
	require.NoError(t, err)
	byPart, err := b.AddSubject(testPlugin, container("api-1", "main"))
	require.NoError(t, err)
	byOtherPart, err := b.AddSubject(testPlugin, container("api-1", "side"))
	require.NoError(t, err)
	reroute := resource("api-1")
	reroute.Route.Connection = "staging"
	byRoute, err := b.AddSubject(testPlugin, reroute)
	require.NoError(t, err)
	wide, err := b.AddSubject(testPlugin, clusterWide())
	require.NoError(t, err)
	wideAgain, err := b.AddSubject(testPlugin, clusterWide())
	require.NoError(t, err)
	incarnation := "another"
	reborn := resource("api-1")
	reborn.Reference.Incarnation = &incarnation
	byIncarnation, err := b.AddSubject(testPlugin, reborn)
	require.NoError(t, err)

	numbers := []uint32{pod, otherPod, byPlugin, byPart, byOtherPart, byRoute, wide, byIncarnation}
	require.Equal(t, []uint32{0, 1, 2, 3, 4, 5, 6, 7}, numbers,
		"subjects that differ by resource, plugin, part, route or incarnation are distinct, and numbered as they came")
	require.Equal(t, wide, wideAgain)
	b.Event(signals.Event{Time: 1, Severity: severity.Info, Subject: pod, ID: "e"})
	frame, err := b.Frame()
	require.NoError(t, err)
	require.Len(t, frame.Meta.Subjects, 8)
	require.NoError(t, frame.Validate(nil))
}

func TestASubjectThatIsRefusedIsNotAddedAndTakesNoNumber(t *testing.T) {
	b := signals.NewEvents(signals.EventsSpec{})
	broken := resource("api-1")
	broken.Reference.Address.ID = ""
	_, err := b.AddSubject(testPlugin, broken)
	requireRule(t, err, signals.RuleSubjectEntry)
	_, err = b.AddSubject("", resource("api-1"))
	requireRule(t, err, signals.RuleSubjectEntry)
	notUTF8 := resource("api-\xff")
	_, err = b.AddSubject(testPlugin, notUTF8)
	requireRule(t, err, signals.RuleSubjectEntry)
	partWithoutResource := clusterWide()
	partWithoutResource.Part = container("a", "b").Part
	_, err = b.AddSubject(testPlugin, partWithoutResource)
	requireRule(t, err, signals.RuleSubjectEntry)

	n, err := b.AddSubject(testPlugin, resource("api-1"))
	require.NoError(t, err)
	require.Zero(t, n, "the refusals took no number")
	frame, err := b.Frame()
	require.NoError(t, err, "a subject that was refused is the caller's, and is not the frame's")
	require.Equal(t, signals.Truncation{}, frame.Meta.Truncated,
		"a subject's text is identity, and is refused and never repaired")
}

func TestTheSubjectTableHoldsTheCap(t *testing.T) {
	b := signals.NewEvents(signals.EventsSpec{})
	for i := range signals.MaxTableEntries {
		_, err := b.AddSubject(testPlugin, resource("pod-"+strconv.Itoa(i)))
		require.NoError(t, err)
	}
	_, err := b.AddSubject(testPlugin, resource("one-more"))
	requireRule(t, err, signals.RuleTableSize)
	again, err := b.AddSubject(testPlugin, resource("pod-0"))
	require.NoError(t, err, "a subject that is in the table is still found")
	require.Zero(t, again)
}

func TestNoDataIsAKindAStatusAndNoFields(t *testing.T) {
	frame := signals.NoData(signals.KindNumeric, signals.StatusUnsupported, "the source has no such signal \xff")
	require.Equal(t, signals.KindNumeric, frame.Meta.Kind)
	require.Equal(t, signals.CurrentVersion(), frame.Meta.Version)
	require.Equal(t, signals.StatusUnsupported, frame.Meta.Status)
	require.Equal(t, "the source has no such signal \uFFFD", frame.Meta.Message)
	require.Equal(t, signals.Cut(signals.CauseUTF8), frame.Meta.Truncated)
	require.Zero(t, frame.Rows)
	require.Nil(t, frame.Fields)
	require.NoError(t, frame.Validate(nil))
}
