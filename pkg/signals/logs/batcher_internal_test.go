package logs

import (
	"bytes"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

//nolint:gochecknoglobals // The instant that the tests start their clocks at: a constant that Go cannot declare.
var epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func lineOf(source SourceRef, size int) Line {
	return Line{Source: source, Time: 1, Body: make([]byte, size)}
}

func TestABatchSealsAt100RowsOrOneMebibyte(t *testing.T) {
	var b Batcher
	for i := 1; i < signals.MaxBatchRows; i++ {
		require.Empty(t, b.Add(lineOf(1, 10), LineCredit(10), nil, epoch), "a batch went with %d lines", i)
	}
	out := b.Add(lineOf(1, 10), LineCredit(10), nil, epoch)
	require.Len(t, out, 1, "the hundredth line completed the batch")
	require.Len(t, out[0].Lines, signals.MaxBatchRows)
	_, open := b.Deadline()
	require.False(t, open, "a batch that has gone has no deadline")
	_, left := b.Take()
	require.False(t, left, "nothing is left to take")
}

func TestABatchGoesBeforeALineThatWouldTakeItPastOneMebibyte(t *testing.T) {
	var b Batcher
	const size = 400 << 10
	for i := range 2 {
		require.Empty(t, b.Add(lineOf(1, size), LineCredit(size), nil, epoch), "line %d completed a batch", i)
	}
	out := b.Add(lineOf(1, size), LineCredit(size), nil, epoch)
	require.Len(t, out, 1)
	require.Len(t, out[0].Lines, 2)
	rest, ok := b.Take()
	require.True(t, ok)
	require.Len(t, rest.Lines, 1, "the third line started the next batch")
}

func TestALineThatAloneReachesTheBytesOfABatchTravelsAlone(t *testing.T) {
	var b Batcher
	b.Add(lineOf(1, 10), LineCredit(10), nil, epoch)
	out := b.Add(lineOf(2, signals.MaxBatchBytes), LineCredit(signals.MaxBatchBytes), nil, epoch)
	require.Len(t, out, 2, "the batch before the line, and the line")
	require.Equal(t, SourceRef(1), out[0].Lines[0].Source)
	require.Len(t, out[0].Lines, 1)
	require.Len(t, out[1].Lines, 1)
	require.Equal(t, SourceRef(2), out[1].Lines[0].Source)
}

func TestAnEventSealsTheOpenBatch(t *testing.T) {
	var b Batcher
	b.Add(lineOf(1, 10), LineCredit(10), nil, epoch)
	b.Add(lineOf(1, 20), LineCredit(20), nil, epoch)
	taken, ok := b.Take()
	require.True(t, ok)
	require.Len(t, taken.Lines, 2, "a report goes after every line that came before it, so the open batch goes first")
	require.Equal(t, LineCredit(10)+LineCredit(20), taken.Credit)
	_, ok = b.Take()
	require.False(t, ok)
	// What comes after the event starts a batch of its own.
	b.Add(lineOf(1, 5), LineCredit(5), nil, epoch)
	next, ok := b.Take()
	require.True(t, ok)
	require.Len(t, next.Lines, 1)
}

// The batcher arms nothing. The one deadline that a batch has is data, from the instant of its first line, and the one
// that owns a clock decides what to do with it: these tests give the instants by hand.
func TestTheDeadlineOfABatchIsItsFirstLinePlusTheDelay(t *testing.T) {
	var b Batcher
	_, open := b.Deadline()
	require.False(t, open, "a batcher that holds nothing has no deadline, and an idle session holds no timer")
	b.Add(lineOf(1, 10), LineCredit(10), nil, epoch)
	b.Add(lineOf(1, 10), LineCredit(10), nil, epoch.Add(15*time.Millisecond))
	at, open := b.Deadline()
	require.True(t, open)
	require.Equal(t, epoch.Add(signals.BatchDelay), at, "later lines do not move it")
	_, _ = b.Take()
	b.Add(lineOf(1, 10), LineCredit(10), nil, epoch.Add(time.Second))
	at, _ = b.Deadline()
	require.Equal(t, epoch.Add(time.Second+signals.BatchDelay), at)
}

func TestTheCreditOfABatchIsTheCreditOfItsLines(t *testing.T) {
	var b Batcher
	for range 100 {
		b.Add(lineOf(1, 10), 77, nil, epoch)
	}
	// The hundredth line sealed the batch; its credit came with it.
	b.Add(lineOf(1, 10), 5, nil, epoch)
	rest, _ := b.Take()
	require.EqualValues(t, 5, rest.Credit)
}

func TestAChunkBecomesLinesAndItsFirstLineBringsTheIntroduction(t *testing.T) {
	c := read(t, "one\ntwo\nthree\n", Options{}).all()[0]
	var b Batcher
	pod := &NewSubject{PluginID: "p", Subject: podSubject("pod-1")}
	intro := &Introduction{Source: 9, ID: "pod-1/main", Subject: 1, NewSubject: pod}
	require.Empty(t, b.AddChunk(c, 9, signals.OriginPrevious, intro, epoch))
	batch, ok := b.Take()
	require.True(t, ok)
	require.Len(t, batch.Lines, 3)
	require.Len(t, batch.Introductions, 1)
	require.Equal(t, "two", string(batch.Lines[1].Body))
	require.Equal(t, signals.OriginPrevious, batch.Lines[2].Origin)
	require.Equal(t, c.Credit, batch.Credit)
	require.Equal(t, SourceRef(9), batch.Lines[2].Source)
}

func TestABatchAllocatesAConstantNumberOfTimes(t *testing.T) {
	var b Batcher
	body := bytes.Repeat([]byte("x"), 100)
	allocs := testing.AllocsPerRun(20, func() {
		for range signals.MaxBatchRows {
			b.Add(Line{Source: 1, Time: 1, Body: body}, 1, nil, epoch)
		}
	})
	require.LessOrEqual(t, allocs, 3.0, "the rows of a batch are made once, and the batch that goes")
}

// The frame.

func TestABatchBecomesAFrameThatValidatesWithTheTablesOfItsSession(t *testing.T) {
	var (
		num    Numbering
		tables signals.SessionTables
	)
	b := Batcher{Source: signals.Source{PluginID: "p", ConnectionID: "prod", Native: true}}
	pod := &NewSubject{PluginID: "p", Subject: podSubject("pod-1")}
	b.Add(Line{Source: 1, Time: 10, Body: []byte("first"), Severity: severity.Error}, 1, &Introduction{
		Source: 1, ID: "pod-1/main", Labels: []signals.Label{{Key: "container", Value: "main"}}, TimesAreSource: true,
		Subject: 1, NewSubject: pod,
	}, epoch)
	b.Add(Line{Source: 1, Time: 20, Body: []byte("second"), Replay: true}, 1, nil, epoch)
	first, ok := b.Take()
	require.True(t, ok)

	frame, err := first.Frame(signals.Stream{Seq: 1}, &num)
	require.NoError(t, err)
	require.NoError(t, frame.Validate(&tables))
	require.NoError(t, tables.Add(&frame))
	require.Equal(t, signals.KindLogs, frame.Meta.Kind)
	require.Equal(t, "p", frame.Meta.Source.PluginID)
	require.NotNil(t, frame.Meta.Seq)
	require.EqualValues(t, 1, *frame.Meta.Seq)
	require.Len(t, frame.Meta.Subjects, 1)
	require.Len(t, frame.Meta.Sources, 1)
	require.Equal(t, "pod-1/main", frame.Meta.Sources[0].ID)
	require.True(t, frame.Meta.Sources[0].TimesAreSource)
	require.Equal(t, 2, frame.Rows)
	require.Equal(t, "first", string(frame.Fields[1].Bytes(0)))
	require.Equal(t, "second", string(frame.Fields[1].Bytes(1)))
	require.Equal(t, []int64{10, 20}, frame.Fields[0].Times)
	require.Equal(t, []uint16{uint16(severity.Error.Rank()), 0}, frame.Fields[2].Codes)
	require.NotNil(t, frame.Fields[2].Valid, "the second line has no severity, a null")

	// The second frame names the first source by its number and introduces another source of the same subject.
	sidecar := &Introduction{Source: 2, ID: "pod-1/sidecar", Subject: 1}
	b.Add(Line{Source: 2, Time: 30, Body: []byte("third")}, 1, sidecar, epoch)
	b.Add(Line{Source: 1, Time: 31, Body: []byte("fourth")}, 1, nil, epoch)
	second, _ := b.Take()
	next := signals.Stream{Seq: 2, FirstSubject: 1, FirstSource: 1}
	frame2, err := second.Frame(next, &num)
	require.NoError(t, err)
	require.NoError(t, frame2.Validate(&tables))
	require.NoError(t, tables.Add(&frame2))
	require.Empty(t, frame2.Meta.Subjects, "an entry is sent once, in the frame of its first use")
	require.Len(t, frame2.Meta.Sources, 1)
	require.EqualValues(t, 1, frame2.Meta.Sources[0].N)
	require.Equal(t, []uint32{1, 0}, frame2.Fields[3].Refs)
	n, ok := num.SourceNumber(2)
	require.True(t, ok)
	require.EqualValues(t, 1, n)
	subject, ok := num.SubjectNumber(1)
	require.True(t, ok)
	require.EqualValues(t, 0, subject)

	num.Retire([]SourceRef{1, 2}, []SubjectRef{1})
	_, ok = num.SourceNumber(1)
	require.False(t, ok)
}

func TestTheFrameSaysUTF8WhenABodyWasRepaired(t *testing.T) {
	var num Numbering
	for _, repaired := range []bool{false, true} {
		var b Batcher
		b.Add(Line{Source: 1, Body: []byte("x"), Repaired: repaired}, 1, &Introduction{
			Source: 1, ID: "s", Subject: 1, NewSubject: &NewSubject{PluginID: "p", Subject: podSubject("pod")},
		}, epoch)
		batch, _ := b.Take()
		require.Equal(t, repaired, batch.Repaired)
		frame, err := batch.Frame(signals.Stream{Seq: 1}, &num)
		require.NoError(t, err)
		if repaired {
			require.Equal(t, signals.Cut(signals.CauseUTF8), frame.Meta.Truncated)
		} else {
			require.Equal(t, signals.Truncation{}, frame.Meta.Truncated)
		}
		num = Numbering{}
	}
}

func TestAFrameThatCannotBeMadeLeavesTheNumberingAsItWas(t *testing.T) {
	var num Numbering
	var b Batcher
	pod := &NewSubject{PluginID: "p", Subject: podSubject("pod")}
	good := &Introduction{Source: 1, ID: "a", Subject: 1, NewSubject: pod}
	b.Add(Line{Source: 1, Body: []byte("x")}, 1, good, epoch)
	b.Add(Line{Source: 2, Body: []byte("y")}, 1, &Introduction{Source: 2, ID: "", Subject: 1}, epoch)
	batch, _ := b.Take()
	_, err := batch.Frame(signals.Stream{Seq: 1}, &num)
	require.Error(t, err)
	_, ok := num.SourceNumber(1)
	require.False(t, ok, "the numbers of a frame that was not made were not taken")
	_, ok = num.SubjectNumber(1)
	require.False(t, ok)
}

func TestALineOfASourceThatNothingIntroducedIsRefused(t *testing.T) {
	var num Numbering
	var b Batcher
	b.Add(Line{Source: 5, Body: []byte("x")}, 1, nil, epoch)
	batch, _ := b.Take()
	_, err := batch.Frame(signals.Stream{Seq: 1}, &num)
	require.Error(t, err)
}

func TestAnIntroductionIsValidatedBeforeTheBatcherTakesIt(t *testing.T) {
	ok := Introduction{Source: 1, ID: "a", Subject: 1, NewSubject: &NewSubject{PluginID: "p", Subject: podSubject("pod")}}
	require.NoError(t, ValidateIntroduction(&ok))
	for name, change := range map[string]func(*Introduction){
		"an empty id":            func(i *Introduction) { i.ID = "" },
		"an id that is too long": func(i *Introduction) { i.ID = strings.Repeat("a", signals.MaxSourceIDBytes+1) },
		"too many labels": func(i *Introduction) {
			for k := range signals.MaxLabels + 1 {
				i.Labels = append(i.Labels, signals.Label{Key: "k" + strconv.Itoa(k), Value: "v"})
			}
		},
		"a label key that is refused": func(i *Introduction) { i.Labels = []signals.Label{{Key: "__proto__", Value: "v"}} },
		"a label value that is too long": func(i *Introduction) {
			i.Labels = []signals.Label{{Key: "k", Value: strings.Repeat("v", signals.MaxSourceLabelValueBytes+1)}}
		},
		"a subject that is not valid": func(i *Introduction) { i.NewSubject.Subject.Route.Connection = "" },
		"a plugin that is not named":  func(i *Introduction) { i.NewSubject.PluginID = "" },
	} {
		in := ok
		in.NewSubject = &NewSubject{PluginID: ok.NewSubject.PluginID, Subject: ok.NewSubject.Subject}
		change(&in)
		require.Error(t, ValidateIntroduction(&in), name)
	}
}
