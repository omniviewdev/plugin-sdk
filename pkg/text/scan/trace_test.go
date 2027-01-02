package scan_test

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/text/scan"
)

// fold returns the lines of each entry of a log, as a view folds them.
func fold(lines [][]byte) []int {
	s, r, traces := newScanner(scan.NewKeys()), new(scan.Record), new(scan.Traces)
	var entries []int
	for _, line := range lines {
		s.Scan(line, r)
		entries = append(entries, 1)
		for n := traces.Add(line, r); entries[len(entries)-1] < n; {
			last := len(entries) - 1
			entries[last-1] += entries[last]
			entries = entries[:last]
		}
	}
	return entries
}

func TestTracesAreOneEntry(t *testing.T) {
	for name, want := range map[string][]int{
		"go":     {1, 8, 1},
		"java":   {1, 6, 1},
		"python": {1, 6, 1},
		"node":   {1, 3, 1},
		"dotnet": {3, 1},
	} {
		t.Run(name, func(t *testing.T) {
			text, err := os.ReadFile("testdata/traces/" + name + ".txt")
			require.NoError(t, err)
			lines := bytes.Split(bytes.TrimSuffix(text, []byte("\n")), []byte("\n"))
			require.Equal(t, want, fold(lines))

			for i, line := range lines {
				lines[i] = append([]byte("\x1b[31m"), append(line, "\x1b[0m"...)...)
			}
			require.Equal(t, want, fold(lines), "in color")
		})
	}
}

func TestALineOfAnotherFormatEndsATrace(t *testing.T) {
	require.Equal(t, []int{2, 1, 1}, fold([][]byte{
		[]byte("Error: no"),
		[]byte("    at place (/app/orders.js:42:9)"),
		[]byte(`{"level":"info"}`),
		[]byte("    at place (/app/orders.js:42:9)"),
	}))
}

// A line of code or a message may look like another format.
func TestALineOfATraceMayLookLikeAnyFormat(t *testing.T) {
	for _, lines := range []string{
		"Traceback (most recent call last):\n  File \"a.py\", line 1, in f\n    {\"key\": null}\n" +
			"NameError: name 'null' is not defined",
		"panic: user=alice action=pay\n\ngoroutine 1 [running]:\nmain.main()\n\t/app/main.go:7 +0x1d",
		"main.rb:4:in 'foo': " + strings.Repeat("no ", 2_000) + "(RuntimeError)\n\tfrom main.rb:7:in '<main>'",
	} {
		split := bytes.Split([]byte(lines), []byte("\n"))
		require.Equal(t, []int{len(split)}, fold(split), "%.60s", lines)
	}
}

func TestALineThatOnlyLooksLikeTheStartOfATraceIsOnItsOwn(t *testing.T) {
	require.Equal(t, []int{1, 1, 1}, fold([][]byte{
		[]byte("Traceback (most recent call last):"), []byte("hello there"), []byte("world"),
	}))
}

// Most lines are in no trace, and they cost no memory. A line that may be in one goes through regular expressions,
// which now and then take some.
func TestAnOrdinaryLineAllocatesNothing(t *testing.T) {
	line, r, traces := []byte("2027-01-01 17:19:02 INFO started in 4.2 seconds"), new(scan.Record), new(scan.Traces)
	newScanner(scan.NewKeys()).Scan(line, r)
	require.Zero(t, testing.AllocsPerRun(100, func() { traces.Add(line, r) }))
}
