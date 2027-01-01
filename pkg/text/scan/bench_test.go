package scan_test

import (
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/text/scan"
)

// BenchmarkScan measures the reading of one line: its format, level, time, message, fields and spans. An operation is
// one line, and the lines are those of testdata. The budget is 1.5 µs a line over the formats, with no allocation.
func BenchmarkScan(b *testing.B) {
	files := samples(b)
	for _, name := range []string{"json", "logfmt", "klog", "access", "plain", "color"} {
		lines := files[name]
		b.Run(name, func(b *testing.B) {
			keys, r := scan.NewKeys(), new(scan.Record)
			s := newScanner(keys)
			size, n := 0, 0
			for _, line := range lines {
				size += len(line)
				s.Scan(line, r)
			}
			b.SetBytes(int64(size / len(lines)))
			b.ReportAllocs()
			for b.Loop() {
				s.Scan(lines[n%len(lines)], r)
				n++
			}
		})
	}
}
