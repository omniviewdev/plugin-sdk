package logs

import (
	"bytes"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/severity"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// A batch is a frame in the message that carries it, and the message is held to the budgets of the wire: a response
// takes a decoder and a conversion at most 64 MiB for its messages, 8 MiB for its texts and numbers, and is at most
// 5 MiB on the wire. Whatever the lines and the entries of a batch are, its frame is inside them, and admission, which
// is what the host runs, says so.

const openOutput = "omniview.sdk.signals.v1.OpenOutput"

// admitted makes the frame the message that a plugin sends, and checks the message against the wire's budgets.
func admitted(t testing.TB, frame signals.Frame) int {
	t.Helper()
	require.LessOrEqual(t, frame.Size(), signals.MaxResponseBytes)
	data, err := proto.Marshal(&signalspb.OpenOutput{
		Session: 1, Output: &signalspb.OpenOutput_Frame{Frame: frame.ToProto()},
	})
	require.NoError(t, err)
	require.LessOrEqual(t, len(data), signals.MaxWireMessageBytes)
	require.NoError(t, signals.AdmitWire(openOutput, data))
	return len(data)
}

// bigSubject is the largest subject that a frame may introduce: its texts are the whole of what a subject may hold.
func bigSubject(n int) resourcev2.Subject {
	// Three long texts: the id, the incarnation that the pod's helper makes of it, and the connection.
	third := signals.MaxSubjectEntryBytes/3 - 200
	s := podSubject("pod-" + strconv.Itoa(n) + strings.Repeat("p", third))
	s.Route.Connection = "prod" + strings.Repeat("c", third)
	return s
}

func bigIntroduction(n int) *Introduction {
	labels := make([]signals.Label, signals.MaxLabels)
	for i := range labels {
		labels[i] = signals.Label{
			Key:   "key" + strconv.Itoa(i) + strings.Repeat("k", signals.MaxSourceLabelKeyBytes-5),
			Value: "v" + strings.Repeat("v", signals.MaxSourceLabelValueBytes-1),
		}
	}
	return &Introduction{
		Source: SourceRef(n), ID: strconv.Itoa(n) + strings.Repeat("i", signals.MaxSourceIDBytes-5), Labels: labels,
		Subject: SubjectRef(n), NewSubject: &NewSubject{PluginID: "p", Subject: bigSubject(n)},
	}
}

func TestABatchOfTheLargestEntriesIsInsideTheBudgetsOfTheWire(t *testing.T) {
	var b Batcher
	var batches []Batch
	body := bytes.Repeat([]byte("x"), 100)
	for n := 1; n <= 300; n++ {
		in := bigIntroduction(n)
		require.NoError(t, ValidateIntroduction(in))
		batches = append(batches, b.Add(Line{Source: SourceRef(n), Time: 1, Body: body}, 1, in, epoch)...)
	}
	if last, ok := b.Take(); ok {
		batches = append(batches, last)
	}
	require.Greater(t, len(batches), 3, "entries this large fill a frame long before a hundred rows")
	for i, batch := range batches {
		require.LessOrEqual(t, len(batch.Lines), signals.MaxBatchRows)
		var num Numbering
		var tables signals.SessionTables
		frame, err := batch.Frame(signals.Stream{Seq: uint64(i + 1)}, &num)
		require.NoError(t, err, "batch %d of %d lines", i, len(batch.Lines))
		require.NoError(t, frame.Validate(&tables))
		require.NoError(t, tables.Add(&frame))
		require.Empty(t, frame.Meta.Truncated.Causes, "nothing was cut to fit")
		admitted(t, frame)
	}
}

func TestABatchOfTheLargestLineIsInsideTheBudgetsOfTheWire(t *testing.T) {
	for _, size := range []int{signals.MaxLogBodyBytes, signals.MaxBatchBytes / 2} {
		var b Batcher
		body := bytes.Repeat([]byte("y"), size)
		in := bigIntroduction(1)
		b.Add(Line{Source: 1, Time: 1, Body: body, Severity: severity.Info}, LineCredit(size), in, epoch)
		out, _ := b.Take()
		var num Numbering
		frame, err := out.Frame(signals.Stream{Seq: 1}, &num)
		require.NoError(t, err)
		require.NoError(t, frame.Validate(&signals.SessionTables{}))
		require.Empty(t, frame.Meta.Truncated.Causes, "a line of a mebibyte is not cut")
		admitted(t, frame)
	}
}

// The most that a hundred small lines cost on the wire is a few bytes each beyond their bodies.
func TestAFullBatchOfSmallLinesIsAFewBytesAboveItsBodies(t *testing.T) {
	var b Batcher
	in := &Introduction{Source: 1, ID: "s", Subject: 1, NewSubject: &NewSubject{PluginID: "p", Subject: podSubject("pod")}}
	var bodies int
	var batches []Batch
	for i := range signals.MaxBatchRows {
		body := []byte("line " + strconv.Itoa(i))
		bodies += len(body)
		batches = append(batches, b.Add(Line{Source: 1, Time: 1_795_000_000_000_000 + int64(i), Body: body,
			Severity: severity.Info}, 1, in, epoch)...)
		in = nil
	}
	require.Len(t, batches, 1)
	var num Numbering
	frame, err := batches[0].Frame(signals.Stream{Seq: 1}, &num)
	require.NoError(t, err)
	wire := admitted(t, frame)
	require.Less(t, wire, bodies+400+20*signals.MaxBatchRows, "a row is a few bytes, and the entries are once")
}
