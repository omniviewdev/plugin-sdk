package scan_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/text/scan"
)

const (
	// updateGolden names the environment variable that makes TestSampleLines write the golden files.
	updateGolden = "UPDATE_GOLDEN"
	// near is when the lines of the tests arrived: 2027-01-01 17:20 UTC. It gives a line without a year its year.
	near = 1_798_824_000_000_000
)

func newScanner(keys *scan.Keys) *scan.Scanner {
	s := scan.NewScanner(keys)
	s.Near = near
	return s
}

// read scans one line by itself.
func read(line string) (*scan.Record, *scan.Keys) {
	keys, r := scan.NewKeys(), new(scan.Record)
	newScanner(keys).Scan([]byte(line), r)
	return r, keys
}

// field returns the value of a field of a line, and its kind.
func field(t *testing.T, line, name string) (string, scan.Kind) {
	t.Helper()
	r, keys := read(line)
	id, ok := keys.Lookup(name)
	require.True(t, ok, "%s is no field of %s", name, line)
	for _, f := range r.Fields {
		if f.Key == id {
			return string(r.Bytes([]byte(line), f.Value)), f.Kind
		}
	}
	return "", scan.KindNone
}

// samples returns the lines of the files in testdata, by the name of the file.
func samples(t testing.TB) map[string][][]byte {
	t.Helper()
	files, err := filepath.Glob("testdata/*.txt")
	require.NoError(t, err)
	out := map[string][][]byte{}
	for _, file := range files {
		text, readErr := os.ReadFile(file)
		require.NoError(t, readErr)
		name := strings.TrimSuffix(filepath.Base(file), ".txt")
		out[name] = bytes.Split(bytes.TrimSuffix(text, []byte("\n")), []byte("\n"))
	}
	require.NotEmpty(t, out)
	return out
}

// draw writes what a reading found: the line, a letter for the kind of each of its characters, and its fields.
func draw(line []byte, r *scan.Record, keys *scan.Keys) string {
	const letters = ".sdbnDSTAIUPMmLk,KE" // by the number of the kind
	var out strings.Builder
	kinds := bytes.Repeat([]byte("."), len(line))
	for _, s := range r.Spans {
		for i := s.Start; i < s.End; i++ {
			kinds[i] = letters[s.Kind]
		}
	}
	for i := 0; i < len(line); {
		c, size := utf8.DecodeRune(line[i:])
		if c == 0x1b {
			c = '␛'
		}
		out.WriteRune(c)
		i += size
	}
	out.WriteString("\n")
	for i := 0; i < len(line); {
		_, size := utf8.DecodeRune(line[i:])
		out.WriteByte(kinds[i])
		i += size
	}
	fmt.Fprintf(&out, "\n%s, level %q, flags %05b", r.Format, r.Level, r.Flags)
	if r.Time != 0 {
		out.WriteString(", " + time.UnixMicro(r.Time).UTC().Format(time.RFC3339Nano))
	}
	fmt.Fprintf(&out, "\nmessage %q\n", r.Bytes(line, r.Message))
	for _, f := range r.Fields {
		fmt.Fprintf(&out, "  %s = %q %s", keys.Name(f.Key), r.Bytes(line, f.Value), f.Kind)
		if at := line[f.At.Start:f.At.End]; !bytes.Equal(at, r.Bytes(line, f.Value)) {
			fmt.Fprintf(&out, " from %q", at)
		}
		out.WriteString("\n")
	}
	for i, s := range r.Styles {
		fmt.Fprintf(&out, "  style %d %+v\n", i+1, s)
	}
	return out.String()
}

// The lines are in the formats of well-known programs, and their golden files show what each reading finds.
func TestSampleLines(t *testing.T) {
	for name, lines := range samples(t) {
		t.Run(name, func(t *testing.T) {
			keys, r := scan.NewKeys(), new(scan.Record)
			s := newScanner(keys)
			var got strings.Builder
			for _, line := range lines {
				s.Scan(line, r)
				got.WriteString(draw(line, r, keys) + "\n")
			}
			golden := filepath.Join("testdata", name+".golden")
			if os.Getenv(updateGolden) != "" {
				require.NoError(t, os.WriteFile(golden, []byte(got.String()), 0o600))
			}
			want, err := os.ReadFile(golden)
			require.NoError(t, err, "run %s=1 go test ./pkg/text/scan", updateGolden)
			require.Equal(t, string(want), got.String())
		})
	}
}
