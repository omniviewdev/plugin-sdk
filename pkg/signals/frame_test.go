package signals_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// Size is the bytes that a frame holds: its columns, its tables and the text of its fields and its meta, and no Go
// header.
func TestSizeCountsTheBytesAFrameHolds(t *testing.T) {
	incarnation := "uid-1"
	frame := signals.Frame{
		Meta: signals.Meta{
			Source:  signals.Source{PluginID: "k8s", ConnectionID: "prod"},
			Message: "",
			Subjects: []signals.SubjectEntry{{
				N: 0, PluginID: "k8s", AddressKey: "key",
				Subject: resourcev2.Subject{
					Route: resourcev2.AccessRoute{Connection: "prod"},
					Reference: &resourcev2.ResourceReference{
						Address: resourcev2.ResourceAddress{
							Provider: "p", Authority: "au", Type: "ty", ID: "id",
							Scope: []resourcev2.ScopeEntry{{Dimension: "ns", Value: "d"}},
						},
						Incarnation: &incarnation,
					},
					Part: &resourcev2.Part{Kind: "c", Name: "main"},
				},
			}},
			Sources: []signals.SourceEntry{{N: 0, ID: "src", Labels: []signals.Label{{Key: "k", Value: "vv"}}}},
		},
		Rows: 3,
		Fields: []signals.Field{
			{Name: "time", Type: signals.TypeTime, Grid: signals.Grid{From: 1, Step: 1}},
			{
				Name: "value", Display: "Value", Type: signals.TypeNumber, Unit: unit.Bytes,
				Labels: []signals.Label{{Key: "pod", Value: "api"}}, Numbers: []float64{1, 2, 3}, Valid: []byte{0b101},
			},
			{Name: "body", Type: signals.TypeString, Blob: []byte("abcde"), Offsets: []uint32{0, 1, 3, 5}},
			{Name: "n", Type: signals.TypeInt, Ints: []int64{1, 2, 3}},
			{Name: "t", Type: signals.TypeTime, Times: []int64{1, 2, 3}},
			{Name: "e", Type: signals.TypeEnum, Codes: []uint16{1, 2, 3}},
			{Name: "s", Type: signals.TypeSubject, Refs: []uint32{0, 0, 0}},
			{Name: "b", Type: signals.TypeBool, Bits: []byte{0b011}},
		},
	}
	want := 0
	// The source.
	want += len("k8s") + len("prod")
	// The subject entry: its number, plugin id, key and route, its address, scope, incarnation and part.
	want += 4 + len("k8s") + len("key") + len("prod")
	want += len("p") + len("au") + len("ty") + len("id")
	want += len("ns") + len("d") + len(incarnation) + len("c") + len("main")
	// The log source: its number, subject, flag, id and a label.
	want += 4 + 4 + 1 + len("src") + len("k") + len("vv")
	// The grid field: its name and the grid. Then the value field: text, 3 doubles and a byte of validity.
	want += len("time") + 16
	want += len("value") + len("Value") + len("bytes") + len("pod") + len("api") + 3*8 + 1
	// The string field, 5 bytes and 4 offsets, then the int, time, enum, subject and bool fields.
	want += len("body") + 5 + 4*4
	want += len("n") + 3*8
	want += len("t") + 3*8
	want += len("e") + 3*2
	want += len("s") + 3*4
	want += len("b") + 1
	require.Equal(t, want, frame.Size())
}

func TestSizeOfAnEmptyFrameHoldsOnlyItsText(t *testing.T) {
	require.Zero(t, signals.Frame{}.Size())
	failed := signals.NoData(signals.KindLogs, signals.StatusFailed, "the source failed")
	require.Equal(t, len("the source failed"), failed.Size())
}

// A frame of a series on a grid holds a few bytes for a point: a double and a validity bit.
func TestAGridSeriesHoldsAboutEightBytesAPoint(t *testing.T) {
	small, large := podSeries(t, 100), podSeries(t, signals.MaxPoints)
	perPoint := float64(large.Size()-small.Size()) / float64(signals.MaxPoints-100)
	require.InDelta(t, 8, perPoint, 0.001, "a point of a series with no gap is its double and nothing else")
	gaps := gridSeries(t, signals.MaxPoints)
	require.InDelta(t, 8.125, float64(gaps.Size()-gridSeries(t, 0).Size())/float64(signals.MaxPoints), 0.001,
		"a series with a gap adds one bit for a point")
}

func TestFieldAccessors(t *testing.T) {
	logs := logsFrame(t, 20)
	body := &logs.Fields[1]
	for i := range logs.Rows {
		require.Equal(t, "line "+itoa(i)+" of the log", string(body.Bytes(i)))
	}
	original := body.Bytes(3)
	require.Same(t, &body.Blob[body.Offsets[3]], &original[0], "Bytes is a view of the blob, which is not copied")

	grid := gridSeries(t, 5)
	require.Equal(t, int64(testStart), grid.Fields[0].TimeAt(0))
	require.Equal(t, int64(testStart+4*testStep), grid.Fields[0].TimeAt(4))
	off := irregularSeries(t, 5)
	require.Equal(t, off.Fields[0].Times[3], off.Fields[0].TimeAt(3))

	replay := &logs.Fields[5]
	require.True(t, replay.Bool(0), "the first line is a replay line")
	require.False(t, replay.Bool(1))
	require.True(t, replay.Bool(13))

	severity := &logs.Fields[2]
	require.True(t, severity.IsNull(0))
	require.False(t, severity.IsNull(1))
	noNulls := &logs.Fields[1]
	require.False(t, noNulls.IsNull(0), "a field with no validity bits has a value in every row")
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var digits []byte
	for ; i > 0; i /= 10 {
		digits = append([]byte{byte('0' + i%10)}, digits...)
	}
	return string(digits)
}

func TestCutIsTheTruncationOfItsCauses(t *testing.T) {
	require.Equal(t, signals.Truncation{}, signals.Cut(), "no cause is not truncated")
	rows := signals.Truncation{Truncated: true, Causes: []signals.Cause{signals.CauseRows}}
	require.Equal(t, rows, signals.Cut(signals.CauseRows))
	three := signals.Truncation{
		Truncated: true, Causes: []signals.Cause{signals.CauseRows, signals.CauseBytes, signals.CauseClockSkew},
	}
	require.Equal(t, three,
		signals.Cut(signals.CauseClockSkew, signals.CauseBytes, signals.CauseRows, signals.CauseBytes, signals.CauseRows),
		"the causes are in code order, each once, whatever order they came in")
	causes := []signals.Cause{signals.CauseUTF8, signals.CauseRows}
	signals.Cut(causes...)
	require.Equal(t, []signals.Cause{signals.CauseUTF8, signals.CauseRows}, causes, "the argument is not reordered")
}
