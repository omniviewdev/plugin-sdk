package scan_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/text/scan"
)

// check holds what is true of every record: the spans are in order, do not overlap and cut no character in two, and
// every place lies in the line or in Own.
func check(t testing.TB, line []byte, r *scan.Record) {
	t.Helper()
	valid := utf8.Valid(line)
	boundary := func(i uint32) bool { return !valid || int(i) == len(line) || utf8.RuneStart(line[i]) }
	at := uint32(0)
	for _, s := range r.Spans {
		require.True(t, s.Start >= at && s.End > s.Start && int(s.End) <= len(line), "span %v after %d in %q", s, at, line)
		require.True(t, s.Kind != scan.KindNone || s.Style != 0, "span %v says nothing", s)
		require.LessOrEqual(t, int(s.Style), len(r.Styles))
		require.True(t, boundary(s.Start) && boundary(s.End), "span %v cuts a character in %q", s, line)
		at = s.End
	}
	inside := func(v scan.Text) bool {
		n := len(line)
		if v.Owned {
			n = len(r.Own)
		}
		return v.Start <= v.End && int(v.End) <= n
	}
	require.True(t, inside(r.Message), "message %v in %q", r.Message, line)
	require.LessOrEqual(t, len(r.Fields), scan.MaxFields)
	for _, f := range r.Fields {
		require.True(t, inside(f.Value) && f.At.Start <= f.At.End && int(f.At.End) <= len(line), "field %v in %q", f, line)
		require.True(t, f.Value.Owned || f.Value.Range == f.At, "field %v in %q", f, line)
		require.True(t, f.Kind > scan.KindNone && f.Kind < scan.KindMethod+1, "field %v in %q", f, line)
	}
	require.NotEmpty(t, r.Format)
	require.True(t, r.Level == "" || r.Level.Valid())
	if r.Flags&scan.FlagColored == 0 {
		require.Equal(t, line, r.Readable(line))
	} else {
		require.NotContains(t, string(r.Readable(line)), "\x1b")
	}
}

// FuzzScan holds what is true of every record, that a line is read in the same way whatever was read before it, and
// that the line itself stays as it is.
func FuzzScan(f *testing.F) {
	for _, lines := range samples(f) {
		for _, line := range lines {
			f.Add(line)
		}
	}
	for _, line := range []string{
		"", "{", "[", "'", `{"`, `{"a":`, `{"a":"\`, `{"a":"\u12`, "a=", "a =", `a="`, `a="\"b="\"`,
		`"a":`, `"a": tru`, "a=),)}]", "\x1b[", "\x1b]0;", "\x1b[38;5;m", "\x1b[38;2;1;m", "\x1b[38:2:", "\x1b(", "\x1b(B",
		"x [01/Jan/2027:17:19:02 +0000] \"", "I0101 17:19:02", "Jan  1 17:19:02",
	} {
		f.Add([]byte(line))
	}
	keys, reused := scan.NewKeys(), new(scan.Record)
	s := newScanner(keys)
	f.Fuzz(func(t *testing.T, line []byte) {
		if keys.Len() > scan.MaxKeys/2 {
			keys = scan.NewKeys()
			s = newScanner(keys)
		}
		before := bytes.Clone(line)
		s.Scan(line, reused)
		require.Equal(t, before, line, "the line changed")
		check(t, line, reused)

		fresh, names := read(string(line))
		require.Equal(t, draw(line, fresh, names), draw(line, reused, keys))
	})
}

// values lists the fields of a JSON object in order, as name=value and as encoding/json reads them. The decoder stands
// after the opening brace.
func values(t *testing.T, line []byte, d *json.Decoder, path string) []string {
	t.Helper()
	next := func() json.Token {
		token, err := d.Token()
		require.NoError(t, err)
		return token
	}
	var out []string
	for d.More() {
		key, _ := next().(string)
		name := path + key
		switch v := next().(type) {
		case json.Delim:
			if v == '{' {
				out = append(out, values(t, line, d, name+".")...)
				continue
			}
			start := d.InputOffset() - 1
			for depth := 1; depth > 0; {
				if inner, ok := next().(json.Delim); ok && (inner == '[' || inner == '{') {
					depth++
				} else if ok {
					depth--
				}
			}
			out = append(out, name+"="+string(line[start:d.InputOffset()]))
		case nil:
			out = append(out, name+"=null")
		default:
			out = append(out, fmt.Sprintf("%s=%v", name, v))
		}
	}
	next()
	return out
}

// FuzzJSON holds that an object that encoding/json accepts is read as JSON and has the same fields.
func FuzzJSON(f *testing.F) {
	for _, line := range samples(f)["json"] {
		f.Add(line)
	}
	f.Add([]byte(`{"a":"\ud83d\ude00\ud83d x\/\b\f\r\t","b.c":[],"d":{"e":-1.5e+3}}`))
	f.Add([]byte(`{"":{"level":"error"},"level":"info"}`))
	f.Fuzz(func(t *testing.T, line []byte) {
		if !json.Valid(line) || bytes.TrimSpace(line)[0] != '{' {
			return
		}
		r, keys := read(string(line))
		if r.Flags&(scan.FlagCut|scan.FlagHidden) != 0 { // encoding/json replaces what is not UTF-8
			return
		}
		require.Equal(t, scan.JSON, r.Format, "%q", line)
		var got []string
		for _, field := range r.Fields {
			got = append(got, keys.Name(field.Key)+"="+string(r.Bytes(line, field.Value)))
		}
		d := json.NewDecoder(bytes.NewReader(line))
		d.UseNumber()
		_, err := d.Token()
		require.NoError(t, err)
		require.Equal(t, values(t, line, d, ""), got, "%q", line)
	})
}

// TestDamagedLines reads the samples with a few bytes changed and the end cut off.
func TestDamagedLines(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: reads 30,000 damaged lines")
	}
	random := rand.New(rand.NewPCG(1, 2))
	s, r := newScanner(scan.NewKeys()), new(scan.Record)
	for _, lines := range samples(t) {
		for i := range 5_000 {
			line := bytes.Clone(lines[i%len(lines)])
			for range random.IntN(4) {
				line[random.IntN(len(line))] = byte(random.IntN(256))
			}
			line = line[:random.IntN(len(line)+1)]
			s.Scan(line, r)
			check(t, line, r)
		}
	}
}

func TestScanAllocatesNothing(t *testing.T) {
	files := samples(t)
	s, r := newScanner(scan.NewKeys()), new(scan.Record)
	all := func() {
		for _, lines := range files {
			for _, line := range lines {
				s.Scan(line, r)
			}
		}
	}
	all()
	require.Zero(t, testing.AllocsPerRun(20, all))
}
