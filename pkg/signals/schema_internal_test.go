package signals

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/severity"
)

// The index constants of each kind are the places of its fields, which the builders and the checks of a kind use to
// find a field. They are one list with the schema, and this fails when they are not.
func TestTheIndexConstantsAreThePlacesOfTheSchemasFields(t *testing.T) {
	for _, tc := range []struct {
		kind  Kind
		roles []string
		at    []int
	}{
		{
			KindSeries,
			[]string{roleTime, roleValue},
			[]int{seriesTime, seriesValue},
		},
		{
			KindNumeric,
			[]string{roleSubject, roleValue, roleStatus, roleObservedAt},
			[]int{numericSubject, numericValue, numericStatus, numericObservedAt},
		},
		{
			KindLogs,
			[]string{roleTime, roleBody, roleSeverity, roleSource, roleOrigin, roleReplay},
			[]int{logsTime, logsBody, logsSeverity, logsSource, logsOrigin, logsReplay},
		},
		{
			KindEvents,
			[]string{
				roleTime, roleLast, roleSeverity, roleReason, roleMessage, roleSubject, roleCount, roleID, roleOrigin,
			},
			[]int{
				eventsTime, eventsLast, eventsSeverity, eventsReason, eventsMessage, eventsSubject, eventsCount, eventsID,
				eventsOrigin,
			},
		},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			s, ok := schemaOf(tc.kind)
			require.True(t, ok)
			require.Len(t, tc.roles, s.n)
			require.LessOrEqual(t, s.n, maxFields)
			for i, role := range tc.roles {
				require.Equal(t, i, tc.at[i], "the constant of %s is its place", role)
				require.Equal(t, role, s.fields[i].role)
			}
		})
	}
	_, ok := schemaOf("traces")
	require.False(t, ok)
}

// Every field of every kind has a type, and a type that a field may have: an enum names how many words it has, a string
// how long a value may be, and no field other than a value field is named by its signal.
func TestTheSchemasAreWellFormed(t *testing.T) {
	for _, kind := range Kinds() {
		s, _ := schemaOf(kind)
		for i := range s.n {
			spec := s.fields[i]
			where := string(kind) + " " + spec.role
			require.NotZero(t, spec.typ.Code(), "%s has a type", where)
			require.Equal(t, spec.typ == TypeEnum, spec.codes > 0, "%s: an enum has a vocabulary, and nothing else", where)
			require.Equal(t, spec.typ == TypeString, spec.bytes > 0, "%s: a string has a cap, and nothing else", where)
			require.Equal(t, spec.typ == TypeNumber || spec.typ == TypeInt, spec.unit, "%s: units are for numbers", where)
			require.Equal(t, spec.role == roleValue, spec.signal, "%s: the value field is named by its signal", where)
			seriesValueField := kind == KindSeries && spec.role == roleValue
			require.True(t, !spec.labels || seriesValueField, "%s: only the value field of a series has labels", where)
		}
		require.Positive(t, s.maxRows)
		require.LessOrEqual(t, s.maxRows, MaxRows)
	}
}

// The codes of the enum fields that a schema says are the codes of the vocabularies, which a column holds as they are.
func TestTheEnumFieldsHaveTheWordsOfTheirVocabularies(t *testing.T) {
	logs, _ := schemaOf(KindLogs)
	require.Equal(t, len(severity.All()), logs.fields[logsSeverity].codes)
	require.Equal(t, len(LogOrigins()), logs.fields[logsOrigin].codes)
	numeric, _ := schemaOf(KindNumeric)
	require.Equal(t, len(Statuses()), numeric.fields[numericStatus].codes)
	events, _ := schemaOf(KindEvents)
	require.Equal(t, len(severity.All()), events.fields[eventsSeverity].codes)
}

// A builder stops adding rows when the frame would pass MaxResponseBytes, and it counts the bytes as it goes, so that
// the count is never below what Size says of the frame that it makes: a frame that a builder makes with its count at
// the cap is one that Validate accepts. It may count more, by a byte for a bit that a byte holds.
func TestABuildersCountOfBytesIsNeverBelowTheSizeOfItsFrame(t *testing.T) {
	pod := func(name string) resourcev2.Subject {
		return resourcev2.Subject{
			Route: resourcev2.AccessRoute{Connection: "prod"},
			Reference: &resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{
				Provider: "kubernetes", Authority: "a", Type: "core/v1/Pod", ID: name,
			}},
			Part: &resourcev2.Part{Kind: "container", Name: "main"},
		}
	}
	const rows = 300
	type counted struct {
		name  string
		size  int
		frame Frame
	}
	var all []counted
	add := func(name string, size int, frame Frame, err error) {
		require.NoError(t, err)
		all = append(all, counted{name, size, frame})
	}

	labels := []Label{{Key: "pod", Value: "a"}}
	series := NewGridSeries(SeriesSpec{Signal: "cpu", Display: "CPU", Labels: labels}, Grid{From: 1, Step: 1})
	_, _ = series.AddSubject("kubernetes", pod("a"))
	for i := range rows {
		if i%7 == 6 {
			series.Gap()
		} else {
			series.Point(float64(i))
		}
	}
	size := series.size
	frame, err := series.Frame()
	add("a series on a grid", size, frame, err)

	off := NewSeries(SeriesSpec{Signal: "cpu"})
	_, _ = off.AddSubject("kubernetes", pod("a"))
	for i := range rows {
		off.Point(int64(i+1), float64(i))
	}
	size = off.size
	frame, err = off.Frame()
	add("a series off a grid", size, frame, err)

	numeric := NewNumeric(NumericSpec{Signal: "cpu"})
	for i := range 100 {
		n, _ := numeric.AddSubject("kubernetes", pod("pod-"+strconv.Itoa(i)))
		if i%3 == 0 {
			numeric.NoValue(n, StatusMissing, 0)
		} else {
			numeric.Value(n, 1, int64(i+1))
		}
	}
	size = numeric.size
	frame, err = numeric.Frame()
	add("a numeric frame", size, frame, err)

	logs := NewLogs(LogsSpec{})
	subject, _ := logs.AddSubject("kubernetes", pod("a"))
	source, _ := logs.AddSource("a/main", subject, true, Label{Key: "k", Value: "v"})
	for i := range rows {
		line := Line{Source: source, Time: int64(i), Body: []byte(strings.Repeat("x", i%40)), Replay: i%5 == 0}
		if i%3 != 0 {
			line.Severity = severity.Warning
		}
		logs.Line(line)
	}
	size = logs.size
	frame, err = logs.Frame()
	add("a logs frame", size, frame, err)

	events := NewEvents(EventsSpec{})
	subject, _ = events.AddSubject("kubernetes", pod("a"))
	for i := range rows {
		event := Event{
			Time: int64(i + 1), Severity: severity.Info, Reason: "r", Message: strings.Repeat("m", i%30),
			Subject: subject, ID: "event-" + strconv.Itoa(i), Origin: "kubelet",
		}
		if i%4 == 0 {
			event.Last, event.Count = int64(i+2), int64(i+1)
		}
		events.Event(event)
	}
	size = events.size
	frame, err = events.Frame()
	add("an events frame", size, frame, err)

	for _, c := range all {
		t.Run(c.name, func(t *testing.T) {
			require.GreaterOrEqual(t, c.size, c.frame.Size(), "the builder's count is not below the frame's size")
			// The count over-counts the bit sets by a byte for a row each, and nothing else.
			require.LessOrEqual(t, c.size-c.frame.Size(), 3*c.frame.Rows, "and not by more than a few bytes for a row")
			require.NoError(t, c.frame.Validate(nil))
		})
	}
}
