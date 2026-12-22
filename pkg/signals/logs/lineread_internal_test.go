package logs

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

type scanned struct {
	ts   int64
	text string
	head bool
}

func scanWith(t testing.TB, input string, sz sizes) []scanned {
	t.Helper()
	var out []scanned
	err := scanLines(strings.NewReader(input), sz, nil, func(p piece) bool {
		out = append(out, scanned{p.ts, string(p.content), p.head})
		return true
	})
	require.NoError(t, err)
	return out
}

func scan(t testing.TB, input string) []scanned { return scanWith(t, input, defaultSizes()) }

func texts(lines []scanned) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = l.text
	}
	return out
}

func TestScanLinesSplitsOnLineBreaksAndTrimsACarriageReturn(t *testing.T) {
	require.Equal(t, []string{"a", "b", "", "c"}, texts(scan(t, "a\r\nb\n\nc")))
	require.Empty(t, scan(t, ""))
	require.Equal(t, []string{"last"}, texts(scan(t, "last\n")))
}

func TestScanLinesReadsTheTimestampThatStartsALine(t *testing.T) {
	want := time.Date(2026, 1, 1, 0, 0, 1, 123456000, time.UTC).UnixMicro()
	plain := time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC).UnixMicro()
	for _, tc := range []struct {
		in      string
		ts      int64
		content string
	}{
		{"2026-01-01T00:00:01.123456789Z hello world", want, "hello world"},
		{"2026-01-01T00:00:01.123456Z hello", want, "hello"},
		{"2026-01-01T02:00:01.123456+02:00 hello", want, "hello"},
		{"2026-01-01T00:00:01Z hello", plain, "hello"},
		{"2026-01-01T00:00:01.123456789Z", want, ""},
		{"2026-01-01T00:00:01.123456789Z   spaced", want, "spaced"},
		{"no timestamp here", 0, "no timestamp here"},
		{"2026-13-45T00:00:01Z not a date", 0, "2026-13-45T00:00:01Z not a date"},
		{"2026-01-01 00:00:01 wrong separator", 0, "2026-01-01 00:00:01 wrong separator"},
		{"short", 0, "short"},
	} {
		got := scan(t, tc.in+"\n")
		require.Len(t, got, 1, tc.in)
		require.Equal(t, scanned{tc.ts, tc.content, true}, got[0], tc.in)
	}
}

func TestScanLinesSplitsALineLongerThanTheLimit(t *testing.T) {
	head := "2026-01-01T00:00:01Z "
	second := "2026-01-01T00:00:02Z looks like a timestamp"
	raw := head + strings.Repeat("x", MaxLineBytes-len(head)) + second + strings.Repeat("y", MaxLineBytes)
	got := scan(t, raw+"\nnext\n")
	require.Len(t, got, 4, "the three pieces and the line after")
	require.NotZero(t, got[0].ts)
	require.True(t, got[0].head)
	require.Len(t, got[0].text, MaxLineBytes-len(head))
	// Only the head of a line holds its timestamp: a piece that looks like one is content.
	require.Zero(t, got[1].ts)
	require.False(t, got[1].head)
	require.Len(t, got[1].text, MaxLineBytes)
	require.True(t, strings.HasPrefix(got[1].text, second))
	require.False(t, got[2].head)
	require.Len(t, got[2].text, len(second))
	require.Equal(t, scanned{0, "next", true}, got[3])
}

func TestScanLinesDoesNotInventAnEmptyLineAfterOneThatFillsTheLimit(t *testing.T) {
	got := scan(t, strings.Repeat("y", MaxLineBytes)+"\nafter\n")
	require.Len(t, got, 2)
	require.Len(t, got[0].text, MaxLineBytes)
	require.Equal(t, "after", got[1].text)
}

// endless is a stream of one line that never ends.
type endless struct{ served int }

func (e *endless) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	e.served += len(p)
	return len(p), nil
}

// A line is cut while it is read: the first piece of a line that has no end comes after the bytes of one piece and one
// read buffer, and not after the line, which is never over.
func TestALineIsCutWhileItIsReadAndNeverHeldWhole(t *testing.T) {
	src := &endless{}
	var sizesSeen []int
	err := scanLines(src, defaultSizes(), nil, func(p piece) bool {
		sizesSeen = append(sizesSeen, len(p.content))
		return len(sizesSeen) < 3
	})
	require.ErrorIs(t, err, errScanStopped)
	require.Equal(t, []int{MaxLineBytes, MaxLineBytes, MaxLineBytes}, sizesSeen)
	require.LessOrEqual(t, src.served, 3*MaxLineBytes+2*scanBufferSize,
		"what was read is the pieces and what the buffer holds ahead of them")
}

func TestAPieceNeverHoldsMoreThanTheLimitWhateverTheBufferSize(t *testing.T) {
	line := strings.Repeat("abcdefghij", 40)
	for _, buffer := range []int{16, 17, 64, 4096} {
		for _, limit := range []int{4, 7, 16, 100} {
			sz := sizes{buffer: buffer, line: limit}
			var joined strings.Builder
			for _, p := range scanWith(t, line+"\n", sz) {
				require.LessOrEqual(t, len(p.text), limit, "buffer %d limit %d", buffer, limit)
				joined.WriteString(p.text)
			}
			require.Equal(t, line, joined.String())
		}
	}
}

// A character is not cut in two at the limit: both pieces of a line of valid text are valid text.
func TestALongLineIsCutBetweenCharacters(t *testing.T) {
	for _, character := range []string{"é", "€", "🙂"} {
		for offset := range 6 {
			line := strings.Repeat("a", offset) + strings.Repeat(character, 12)
			for _, buffer := range []int{16, 4096} {
				sz := sizes{buffer: buffer, line: 8}
				var joined strings.Builder
				for _, p := range scanWith(t, line+"\n", sz) {
					require.True(t, utf8.ValidString(p.text), "%q at %d: %q", character, offset, p.text)
					require.LessOrEqual(t, len(p.text), 8)
					joined.WriteString(p.text)
				}
				require.Equal(t, line, joined.String())
			}
		}
	}
	// Bytes that are not text are cut where the limit falls: nothing makes them a character.
	got := scanWith(t, strings.Repeat("\x80", 20)+"\n", sizes{buffer: 16, line: 8})
	require.Equal(t, []int{8, 8, 4}, []int{len(got[0].text), len(got[1].text), len(got[2].text)})
}

// chunked yields its pieces one read at a time.
type chunked struct{ pieces []string }

func (c *chunked) Read(p []byte) (int, error) {
	if len(c.pieces) == 0 {
		return 0, io.EOF
	}
	n := copy(p, c.pieces[0])
	c.pieces[0] = c.pieces[0][n:]
	if c.pieces[0] == "" {
		c.pieces = c.pieces[1:]
	}
	return n, nil
}

func TestScanLinesCallsBeforeReadEachTimeItNeedsMoreBytes(t *testing.T) {
	var events []string
	err := scanLines(&chunked{pieces: []string{"one\ntw", "o\n", "three\n"}}, defaultSizes(),
		func() { events = append(events, "read") },
		func(p piece) bool {
			events = append(events, string(p.content))
			return true
		})
	require.NoError(t, err)
	require.Equal(t, []string{"read", "one", "read", "two", "read", "three", "read"}, events)
}

func TestScanLinesStopsWhenEmitSaysSo(t *testing.T) {
	seen := 0
	err := scanLines(strings.NewReader("a\nb\nc\n"), defaultSizes(), nil, func(piece) bool {
		seen++
		return seen < 2
	})
	require.ErrorIs(t, err, errScanStopped)
	require.Equal(t, 2, seen)
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

func TestScanLinesReturnsTheErrorOfTheReadAndDropsTheLineThatWasCutOff(t *testing.T) {
	boom := errors.New("boom")
	var lines []string
	err := scanLines(io.MultiReader(strings.NewReader("a\npartial"), errReader{boom}), defaultSizes(), nil,
		func(p piece) bool {
			lines = append(lines, string(bytes.Clone(p.content)))
			return true
		})
	require.ErrorIs(t, err, boom)
	require.Equal(t, []string{"a"}, lines, "the head of a line that a broken stream cut off is not a line")
}

func TestScanLinesDeliversTheLastLineOfAStreamThatEndsWithoutALineBreak(t *testing.T) {
	var lines []string
	err := scanLines(strings.NewReader("a\nlast"), defaultSizes(), nil, func(p piece) bool {
		lines = append(lines, string(bytes.Clone(p.content)))
		return true
	})
	require.NoError(t, err)
	require.Equal(t, []string{"a", "last"}, lines)
}

func TestScanLinesDeliversTheLastLineWhenTheStreamEndsWithAReason(t *testing.T) {
	ended := EndedError{Reason: "the container was deleted"}
	var lines []string
	err := scanLines(io.MultiReader(strings.NewReader("a\nlast"), errReader{ended}), defaultSizes(), nil,
		func(p piece) bool {
			lines = append(lines, string(bytes.Clone(p.content)))
			return true
		})
	require.ErrorIs(t, err, ended, "the reason is returned, and io.EOF is not")
	require.Equal(t, []string{"a", "last"}, lines)
}

// What the scan reads is what a model of the format reads, for any bytes and any buffer and limit.
//
//nolint:gocognit // One property after another, over what the scan delivered; splitting it would hide them.
func FuzzScanLines(f *testing.F) {
	for _, seed := range []string{
		"", "a\n", "a\r\nb", "2026-01-01T00:00:01Z hi\n", strings.Repeat("é", 30) + "\n", strings.Repeat("x", 100),
		"\x80\x80\x80\x80\x80\x80\x80\x80\x80\x80\n", "\r\n\r\n", "a\rb\r",
	} {
		f.Add([]byte(seed), uint8(0), uint8(0))
	}
	f.Fuzz(func(t *testing.T, in []byte, bufferChoice, limitChoice uint8) {
		// A limit under the longest timestamp would cut the timestamp, which is a different test.
		sz := sizes{buffer: 16 + int(bufferChoice)%64, line: 40 + int(limitChoice)%40}
		var got []scanned
		err := scanLines(bytes.NewReader(in), sz, nil, func(p piece) bool {
			require.LessOrEqual(t, len(p.content), sz.line)
			if utf8.Valid(in) {
				require.True(t, utf8.Valid(p.content), "a line of valid text is cut between characters")
			}
			got = append(got, scanned{p.ts, string(p.content), p.head})
			return true
		})
		require.NoError(t, err)
		// The model: the lines of the input, each with its timestamp split off, and the pieces of a line joined.
		text := string(in)
		var want []scanned
		var long []bool
		for len(text) > 0 {
			line, rest, found := strings.Cut(text, "\n")
			text = rest
			if !found && line == "" {
				break
			}
			line = strings.TrimSuffix(line, "\r")
			ts, body := splitTimestamp([]byte(line))
			want = append(want, scanned{ts, string(body), true})
			long = append(long, len(line) > sz.line)
		}
		var joined []scanned
		for _, p := range got {
			if p.head || len(joined) == 0 {
				joined = append(joined, p)
				continue
			}
			joined[len(joined)-1].text += p.text
		}
		require.Len(t, joined, len(want))
		for i := range want {
			require.Equal(t, want[i].ts, joined[i].ts)
			if want[i].ts != 0 && long[i] {
				// The spaces after a timestamp are dropped from the first piece, and not from the pieces after it.
				require.True(t, strings.HasSuffix(joined[i].text, want[i].text))
				continue
			}
			require.Equal(t, want[i].text, joined[i].text)
		}
	})
}
