package severity_test

import (
	"bytes"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
)

// benchFiller is text that says no level: the shape of a request log, with words, numbers and a key that is not a
// level.
const benchFiller = `10.0.3.7 GET /api/v1/namespaces/default/pods?limit=500 HTTP/1.1 200 1532 user=alice id=4bf92f35 `

// filler returns n bytes of benchFiller.
func filler(n int) string {
	return string(bytes.Repeat([]byte(benchFiller), n/len(benchFiller)+1)[:n])
}

// benchLine returns a line of n bytes that says no level: the slowest case, in which Detect reads all of it.
func benchLine(n int) []byte { return []byte(filler(n)) }

// benchJSON returns a JSON line of n bytes whose level key is the last field, so that Detect reads all of the line
// before it finds the key.
func benchJSON(n int) []byte {
	const head, tail = `{"ts":"2024-01-01T00:00:00Z","msg":"`, `","level":"warn"}`
	return []byte(head + filler(n-len(head)-len(tail)) + tail)
}

// benchLogfmt returns a logfmt line of n bytes whose level key is the last field.
func benchLogfmt(n int) []byte {
	const head, tail = `ts=2024-01-01T00:00:00Z msg="`, `" level=warn`
	return []byte(head + filler(n-len(head)-len(tail)) + tail)
}

// benchKlog returns a klog line of n bytes: its header answers, and the rest of the line is not read.
func benchKlog(n int) []byte {
	const head = "W1221 10:00:00.123456       1 main.go:10] "
	return []byte(head + filler(n-len(head)))
}

// BenchmarkDetect measures one Detect of a line of 150 bytes and of 4 KiB. The plain line says no level, the
// slowest case. The JSON and logfmt lines say it in their last field. The klog line says it in its header. The
// plan's budget is under 100 ns for 150 bytes of the plain line.
func BenchmarkDetect(b *testing.B) {
	const small, large = 150, 4096
	for _, tc := range []struct {
		name string
		line []byte
		want severity.Severity
	}{
		{"150B", benchLine(small), unknown},
		{"4KB", benchLine(large), unknown},
		{"150B-json", benchJSON(small), severity.Warning},
		{"4KB-json", benchJSON(large), severity.Warning},
		{"150B-logfmt", benchLogfmt(small), severity.Warning},
		{"4KB-logfmt", benchLogfmt(large), severity.Warning},
		{"150B-klog", benchKlog(small), severity.Warning},
		{"4KB-klog", benchKlog(large), severity.Warning},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.SetBytes(int64(len(tc.line)))
			b.ReportAllocs()
			var got severity.Severity
			for b.Loop() {
				got = severity.Detect(tc.line)
			}
			if got != tc.want {
				b.Fatalf("the benchmark line says %q, not %q", got, tc.want)
			}
		})
	}
}
