package logsv2

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

type scanned struct {
	ts   int64
	text string
}

func scan(t *testing.T, input string) []scanned {
	t.Helper()
	var out []scanned
	err := scanLines(strings.NewReader(input), nil, func(ts int64, content []byte) bool {
		out = append(out, scanned{ts, string(content)})
		return true
	})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	return out
}

func texts(lines []scanned) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = l.text
	}
	return out
}

func TestScanLinesSplitsOnLineBreaksAndTrimsACarriageReturn(t *testing.T) {
	got := texts(scan(t, "a\r\nb\n\nc"))
	if want := []string{"a", "b", "", "c"}; !slices.Equal(got, want) {
		t.Fatalf("lines %q, want %q", got, want)
	}
	if got := scan(t, ""); len(got) != 0 {
		t.Fatalf("an empty stream gave %v", got)
	}
	if got := texts(scan(t, "last\n")); !slices.Equal(got, []string{"last"}) {
		t.Fatalf("a closing line break gave %q", got)
	}
}

func TestScanLinesReadsTheTimestampThatStartsALine(t *testing.T) {
	want := time.Date(2026, 1, 1, 0, 0, 1, 123456000, time.UTC).UnixMicro()
	cases := []struct {
		in      string
		ts      int64
		content string
	}{
		{"2026-01-01T00:00:01.123456789Z hello world", want, "hello world"},
		{"2026-01-01T00:00:01.123456Z hello", want, "hello"},
		{"2026-01-01T02:00:01.123456+02:00 hello", want, "hello"},
		{"2026-01-01T00:00:01Z hello", time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC).UnixMicro(), "hello"},
		{"2026-01-01T00:00:01.123456789Z", want, ""},
		{"2026-01-01T00:00:01.123456789Z   spaced", want, "spaced"},
		{"no timestamp here", 0, "no timestamp here"},
		{"2026-13-45T00:00:01Z not a date", 0, "2026-13-45T00:00:01Z not a date"},
		{"2026-01-01 00:00:01 wrong separator", 0, "2026-01-01 00:00:01 wrong separator"},
		{"short", 0, "short"},
	}
	for _, c := range cases {
		got := scan(t, c.in+"\n")
		if len(got) != 1 || got[0].ts != c.ts || got[0].text != c.content {
			t.Errorf("%q: got %+v, want ts %d content %q", c.in, got, c.ts, c.content)
		}
	}
}

func TestScanLinesSplitsALineLongerThanTheLimit(t *testing.T) {
	head := "2026-01-01T00:00:01Z "
	second := "2026-01-01T00:00:02Z looks like a timestamp"
	raw := head + strings.Repeat("x", MaxLineBytes-len(head)) + second + strings.Repeat("y", MaxLineBytes)
	got := scan(t, raw+"\nnext\n")
	if len(got) != 4 {
		t.Fatalf("got %d lines, want the three pieces and the line after", len(got))
	}
	if got[0].ts == 0 || len(got[0].text) != MaxLineBytes-len(head) {
		t.Errorf("first piece: ts %d, %d bytes", got[0].ts, len(got[0].text))
	}
	// Only the head of a line holds its timestamp: a piece that looks like one is content.
	if got[1].ts != 0 || len(got[1].text) != MaxLineBytes || !strings.HasPrefix(got[1].text, second) {
		t.Errorf("second piece: ts %d, %d bytes", got[1].ts, len(got[1].text))
	}
	if got[2].ts != 0 || len(got[2].text) != len(second) {
		t.Errorf("third piece: ts %d, %d bytes", got[2].ts, len(got[2].text))
	}
	if got[3].text != "next" {
		t.Errorf("the line after: %q", got[3].text)
	}
}

func TestScanLinesDoesNotInventAnEmptyLineAfterOneThatFillsTheLimit(t *testing.T) {
	got := scan(t, strings.Repeat("y", MaxLineBytes)+"\nafter\n")
	if len(got) != 2 {
		t.Fatalf("got %d lines, want the full line and the one after", len(got))
	}
	if len(got[0].text) != MaxLineBytes || got[1].text != "after" {
		t.Fatalf("got %d bytes then %q", len(got[0].text), got[1].text)
	}
}

// chunked yields its pieces one read at a time.
type chunked struct {
	pieces []string
	reads  int
}

func (c *chunked) Read(p []byte) (int, error) {
	if len(c.pieces) == 0 {
		return 0, io.EOF
	}
	c.reads++
	n := copy(p, c.pieces[0])
	c.pieces[0] = c.pieces[0][n:]
	if c.pieces[0] == "" {
		c.pieces = c.pieces[1:]
	}
	return n, nil
}

func TestScanLinesCallsBeforeReadEachTimeItNeedsMoreBytes(t *testing.T) {
	src := &chunked{pieces: []string{"one\ntw", "o\n", "three\n"}}
	var events []string
	err := scanLines(src, func() { events = append(events, "read") }, func(_ int64, content []byte) bool {
		events = append(events, string(content))
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"read", "one", "read", "two", "read", "three", "read"}
	if !slices.Equal(events, want) {
		t.Fatalf("events %q, want %q", events, want)
	}
}

func TestScanLinesStopsWhenEmitSaysSo(t *testing.T) {
	var seen int
	err := scanLines(strings.NewReader("a\nb\nc\n"), nil, func(int64, []byte) bool {
		seen++
		return seen < 2
	})
	if !errors.Is(err, errScanStopped) || seen != 2 {
		t.Fatalf("err %v after %d lines", err, seen)
	}
}

func TestScanLinesReturnsTheErrorOfTheReadAndDropsTheLineThatWasCutOff(t *testing.T) {
	boom := errors.New("boom")
	var lines []string
	err := scanLines(io.MultiReader(strings.NewReader("a\npartial"), errReader{boom}), nil, func(_ int64, content []byte) bool {
		lines = append(lines, string(bytes.Clone(content)))
		return true
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err %v, want boom", err)
	}
	if !slices.Equal(lines, []string{"a"}) {
		t.Fatalf("lines %q: the head of a line that a broken stream cut off is not a line; a resume delivers it whole", lines)
	}
}

func TestScanLinesDeliversTheLastLineOfAStreamThatEndsWithoutALineBreak(t *testing.T) {
	var lines []string
	err := scanLines(strings.NewReader("a\nlast"), nil, func(_ int64, content []byte) bool {
		lines = append(lines, string(bytes.Clone(content)))
		return true
	})
	if err != nil || !slices.Equal(lines, []string{"a", "last"}) {
		t.Fatalf("lines %q, err %v", lines, err)
	}
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }
