package severity_test

import (
	"bytes"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
)

// FuzzDetect holds that Detect never panics, never changes the line, and answers a step of the scale or unknown.
func FuzzDetect(f *testing.F) {
	for _, tc := range detectCases() {
		f.Add([]byte(tc.line))
	}
	f.Add([]byte("\x1b["))
	f.Add([]byte("\x1b[\x1b[\x1b["))
	f.Add([]byte(`"level"`))
	f.Add([]byte(`"level":`))
	f.Add([]byte(`"level" :  "`))
	f.Add([]byte("level='"))
	f.Add([]byte("critical"))
	f.Add([]byte("criticalx"))
	f.Add([]byte(`"level":"\`))
	f.Add([]byte(`"\"\"\"level\"=\\\"`))
	f.Add([]byte(`level=level=level=` + "\x1b[31m\x1b["))
	f.Add([]byte(`"@level" = '` + "\x1b"))
	f.Add([]byte("E1221 10:00:0"))
	f.Fuzz(func(t *testing.T, line []byte) {
		before := bytes.Clone(line)
		got := severity.Detect(line)
		if got != unknown && !got.Valid() {
			t.Fatalf("Detect(%q) = %q, which is not a step", line, got)
		}
		if !bytes.Equal(before, line) {
			t.Fatalf("Detect changed the line %q to %q", before, line)
		}
		if again := severity.Detect(bytes.Clone(line)); again != got {
			t.Fatalf("Detect(%q) gave %q and then %q", line, got, again)
		}
	})
}
