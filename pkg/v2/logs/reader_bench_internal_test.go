package logsv2

import (
	"bytes"
	"runtime"
	"testing"
)

// scanBytes is about how much a run of BenchmarkScanLines reads in one iteration, as many lines of the shape as fit.
const scanBytes = 1 << 20

// BenchmarkScanLines measures what the SDK does to a stream before a line is a line: it cuts the stream into lines
// with a 64 KiB buffer and reads the timestamp that starts each. An iteration reads about a mebibyte of lines of
// one shape (at least one line); the throughput is that of the bytes read, and ns/line is the time of one line.
//
//	go test ./pkg/v2/logs -run '^$' -bench '^BenchmarkScanLines$' -benchtime 500ms -count 5
func BenchmarkScanLines(b *testing.B) {
	for _, shape := range logShapes() {
		stream, lines := shape.streamOf(scanBytes)
		b.Run(shape.name, func(b *testing.B) {
			b.SetBytes(int64(len(stream)))
			b.ReportAllocs()
			var got int
			emit := func(_ int64, content []byte) bool {
				got += len(content)
				return true
			}
			reader := bytes.NewReader(stream)
			for b.Loop() {
				reader.Reset(stream)
				if err := scanLines(reader, nil, emit); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*lines), "ns/line")
			if got == 0 {
				b.Fatal("no line was read")
			}
		})
	}
}

// BenchmarkSplitTimestamp measures the reading of the RFC 3339 timestamp that starts a line, by hand and without
// allocation, for the forms a stream gives: the plain UTC one, with the microseconds that Go and Kubernetes
// write, with the nanoseconds that are cut to microseconds, with an offset, and a line that has none.
//
//	go test ./pkg/v2/logs -run '^$' -bench '^BenchmarkSplitTimestamp$' -benchtime 500ms -count 5
func BenchmarkSplitTimestamp(b *testing.B) {
	for _, c := range []struct{ name, line string }{
		{"utc", "2026-01-01T00:00:00Z GET /api/v1/orders/000001 200 served from the cache for the caller"},
		{"micros", "2026-01-01T00:00:00.123456Z GET /api/v1/orders/000001 200 served from the cache for the caller"},
		{"nanos", "2026-01-01T00:00:00.123456789Z GET /api/v1/orders/000001 200 served from the cache for the caller"},
		{"offset", "2026-01-01T02:00:00.123456+02:00 GET /api/v1/orders/000001 200 served from the cache for the caller"},
		{"none", "GET /api/v1/orders/000001 200 served from the cache for the caller, with no time at its start"},
	} {
		line := []byte(c.line)
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			// The result of the split is kept alive past the loop, so that the loop is not made away with.
			var micros int64
			var rest []byte
			for b.Loop() {
				micros, rest = splitTimestamp(line)
			}
			runtime.KeepAlive(rest)
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(max(b.N, 1)), "ns/line")
			if c.name != "none" && micros == 0 {
				b.Fatal("the timestamp was not read")
			}
		})
	}
}
