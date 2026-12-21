package logs

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// No text reaches a frame without the body rule and the cap of a body, whichever way it comes in: a chunk of a reader,
// NewLine, Lifecycle. A Line has no field that a caller sets its body through.

const clipboard = "\x1b]52;c;SGVsbG8=\x07"

// frameOfLines makes the frame of a batch of the lines, and the validation and admission that a host does.
func frameOfLines(t testing.TB, lines ...Line) signals.Frame {
	t.Helper()
	var b Batcher
	in := &Introduction{
		Source: 1, ID: "s", Subject: 1, NewSubject: &NewSubject{PluginID: "p", Subject: podSubject("pod")},
	}
	var batches []Batch
	for _, l := range lines {
		batches = append(batches, b.Add(l, LineCredit(len(l.Body())), in, epoch)...)
		in = nil
	}
	if last, ok := b.Take(); ok {
		batches = append(batches, last)
	}
	require.Len(t, batches, 1)
	batch := batches[0]
	var num Numbering
	frame, err := batch.Frame(signals.Stream{Seq: 1}, &num)
	require.NoError(t, err)
	require.NoError(t, frame.Validate(&signals.SessionTables{}))
	admitted(t, frame)
	return frame
}

func TestNoLineThatANewLineMakesCarriesAClipboardWrite(t *testing.T) {
	for name, line := range map[string]Line{
		"NewLine":   NewLine(1, 1, []byte("copied "+clipboard+" done"), "", "", false),
		"Lifecycle": Lifecycle(1, severity.Info, "resumed "+clipboard, 1, false),
	} {
		frame := frameOfLines(t, line)
		body := frame.Fields[1].Bytes(0)
		requireCleanBody(t, body)
		require.NotContains(t, string(body), "\x1b", name)
		require.Contains(t, string(body), "52;c;SGVsbG8=", "the text of the sequence stays, as inert text")
		require.Equal(t, []signals.Cause{signals.CauseUTF8}, frame.Meta.Truncated.Causes, name)
	}
}

func TestAChunkOfAReaderIsAlsoHeldToTheRule(t *testing.T) {
	c := read(t, "copied "+clipboard+" done\n", Options{})
	var b Batcher
	batches := b.AddChunk(c.all()[0], 1, signals.OriginCurrent, &Introduction{
		Source: 1, ID: "s", Subject: 1, NewSubject: &NewSubject{PluginID: "p", Subject: podSubject("pod")},
	}, epoch)
	require.Empty(t, batches)
	batch, _ := b.Take()
	require.True(t, batch.Repaired)
	require.NotContains(t, string(batch.Lines[0].Body()), "\x1b")
}

func TestTheZeroLineIsAnEmptyBody(t *testing.T) {
	frame := frameOfLines(t, Line{Source: 1})
	require.Empty(t, frame.Fields[1].Bytes(0))
}

func TestALifecycleTextOfAnySizeIsCutAtTheCapOfABody(t *testing.T) {
	for name, text := range map[string]string{
		"plain":                   strings.Repeat("x", 3*signals.MaxLogBodyBytes),
		"NUL, made three as long": strings.Repeat("\x00", signals.MaxLogBodyBytes),
	} {
		line := Lifecycle(1, severity.Warning, text, 1, false)
		require.LessOrEqual(t, len(line.Body()), MaxLineBytes, name)
		requireCleanBody(t, line.Body())
		require.True(t, line.cut, name)
		frame := frameOfLines(t, line)
		require.Contains(t, frame.Meta.Truncated.Causes, signals.CauseBytes, name)
		require.Equal(t, 1, frame.Rows)
	}
}

// A cut never falls inside a colour sequence, whatever makes the body long enough to be cut: it goes before it.
func TestTheCutOfABodyIsBetweenCompleteSequences(t *testing.T) {
	colour := sgr("1", "31")
	for before := MaxLineBytes - len(colour) - 2; before <= MaxLineBytes+1; before++ {
		text := strings.Repeat("a", before) + colour + "tail"
		line := NewLine(1, 1, []byte(text), "", "", false)
		require.LessOrEqual(t, len(line.Body()), MaxLineBytes, "%d", before)
		requireCleanBody(t, line.Body())
		require.True(t, line.cut)
		tail := string(line.Body()[len(line.Body())-3:])
		require.NotContains(t, tail, "\x1b", "%d", before)
		if i := bytes.LastIndexByte(line.Body(), escape); i >= 0 {
			require.Equal(t, colour, string(line.Body()[i:i+len(colour)]), "%d", before)
		}
	}
}

func TestATextThatTheRuleMadeLongerIsCutAfterTheRule(t *testing.T) {
	// Each NUL is three bytes once the rule has made it a replacement character, so that the colour that follows them
	// starts inside the cap of a body and ends after it: the cut goes before it, and no part of it is kept.
	nuls := (MaxLineBytes - 4) / 3
	require.Equal(t, MaxLineBytes-4, 3*nuls)
	text := strings.Repeat("\x00", nuls) + sgr("1", "1") + strings.Repeat("y", MaxLineBytes)
	line := NewLine(1, 1, []byte(text), "", "", false)
	require.Len(t, line.Body(), MaxLineBytes-4)
	require.NotContains(t, string(line.Body()), "\x1b")
	requireCleanBody(t, line.Body())
	require.True(t, line.Repaired())
	require.True(t, line.cut)
}

func FuzzNewLine(f *testing.F) {
	for _, seed := range []string{
		"", "plain", "\x1b[1;31mred\x1b[0m", clipboard, "\x1b[8mx", "a\u202eb\xff\x00\x1b", sgr("38", "5", "1") + "é",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		for _, line := range []Line{
			NewLine(1, 1, in, "", "", false), Lifecycle(1, severity.Info, string(in), 1, false),
		} {
			require.LessOrEqual(t, len(line.Body()), MaxLineBytes)
			requireCleanBody(t, line.Body())
			frameOfLines(t, line)
		}
	})
}
