package severity_test

import (
	"bytes"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
)

// benchLine returns a line of n bytes that says no level: the slowest case, in which Detect reads all of it. It is
// the shape of a request log, with words, numbers, quotes and a key that is not a level.
func benchLine(n int) []byte {
	const unit = `10.0.3.7 - - "GET /api/v1/namespaces/default/pods?limit=500 HTTP/1.1" 200 1532 user=alice id=4bf92f35 `
	return bytes.Repeat([]byte(unit), n/len(unit)+1)[:n]
}

// BenchmarkDetect measures one Detect of a line that says no level. The plan's budget is under 100 ns for 150 bytes.
func BenchmarkDetect(b *testing.B) {
	for _, tc := range []struct {
		name string
		line []byte
	}{
		{"150B", benchLine(150)},
		{"4KB", benchLine(4096)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.SetBytes(int64(len(tc.line)))
			b.ReportAllocs()
			var sink severity.Severity
			for b.Loop() {
				sink = severity.Detect(tc.line)
			}
			if sink != unknown {
				b.Fatalf("the benchmark line says %q", sink)
			}
		})
	}
}
