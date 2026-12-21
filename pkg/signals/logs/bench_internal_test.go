package logs

import (
	"bytes"
	"context"
	"io"
	"runtime"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// The benchmarks have the names and the shapes of logs v2's, so that the comparison suite pairs each with its twin.
// None asserts a number.

// scanBytes is about how much a run of BenchmarkScanLines reads in one iteration.
const scanBytes = 1 << 20

// BenchmarkScanLines measures what the SDK does to a stream before a line is a row: it cuts the stream into lines with
// a 64 KiB buffer and reads the timestamp that starts each. An iteration reads about a mebibyte of lines of one shape.
//
//	go test ./pkg/signals/logs -run '^$' -bench '^BenchmarkScanLines$' -benchtime 500ms -count 5
func BenchmarkScanLines(b *testing.B) {
	for _, shape := range logShapes() {
		stream, lines := shape.streamOf(scanBytes)
		b.Run(shape.name, func(b *testing.B) {
			b.SetBytes(int64(len(stream)))
			b.ReportAllocs()
			var got int
			emit := func(p piece) bool {
				got += len(p.content)
				return true
			}
			reader := bytes.NewReader(stream)
			for b.Loop() {
				reader.Reset(stream)
				if err := scanLines(reader, defaultSizes(), nil, emit); err != nil {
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

// BenchmarkSplitTimestamp measures the reading of the RFC 3339 timestamp that starts a line.
//
//	go test ./pkg/signals/logs -run '^$' -bench '^BenchmarkSplitTimestamp$' -benchtime 500ms -count 5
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

// BenchmarkDetectInReader measures what the severity of a line costs where the reader reads it: the read of a
// mebibyte of lines of each shape through the whole reader, with severity.Detect and with a detector that reads
// nothing, so that the difference is the detection and the rest is the reader.
//
//	go test ./pkg/signals/logs -run '^$' -bench '^BenchmarkDetectInReader$' -benchtime 500ms -count 5
func BenchmarkDetectInReader(b *testing.B) {
	for _, shape := range logShapes() {
		stream, lines := shape.streamOf(scanBytes)
		for _, mode := range []struct {
			name   string
			detect func([]byte) severity.Severity
		}{
			{"detect", severity.Detect},
			{"none", func([]byte) severity.Severity { return "" }},
		} {
			b.Run(shape.name+"/"+mode.name, func(b *testing.B) {
				b.SetBytes(int64(len(stream)))
				b.ReportAllocs()
				reader := bytes.NewReader(stream)
				deliver := func(context.Context, *Chunk) error { return nil }
				for b.Loop() {
					reader.Reset(stream)
					opts := Options{detect: mode.detect}
					if err := ReadSource(context.Background(), io.NopCloser(reader), opts, deliver); err != nil {
						b.Fatal(err)
					}
				}
				b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*lines), "ns/line")
			})
		}
	}
}

// BenchmarkWire measures what a batch costs between the port's types and the bytes of the stream, for one batch of each
// shape of the comparison suite (a hundred lines, or one for the line of a mebibyte): the frame and its message
// (convert), the marshalling of the message (marshal), the unmarshalling into a new message (unmarshal) and the frame
// back from it (convert-back), which is what a host does to a batch it receives.
//
//	go test ./pkg/signals/logs -run '^$' -bench '^BenchmarkWire$' -benchtime 500ms -count 5
func BenchmarkWire(b *testing.B) {
	for _, step := range []string{"convert", "marshal", "unmarshal", "convert-back"} {
		b.Run(step, func(b *testing.B) {
			for _, shape := range logShapes() {
				batch := shape.batch(b)
				frame := &signalspb.OpenOutput_Frame{Frame: frameOf(b, batch).ToProto()}
				message := &signalspb.OpenOutput{Session: 1, Output: frame}
				wire, err := proto.Marshal(message)
				if err != nil {
					b.Fatal(err)
				}
				lines := len(batch.Lines)
				b.Run(shape.name, func(b *testing.B) {
					b.SetBytes(int64(len(wire)))
					b.ReportAllocs()
					switch step {
					case "convert":
						wireConvert(b, batch)
					case "marshal":
						wireMarshal(b, message)
					case "unmarshal":
						wireUnmarshal(b, wire)
					case "convert-back":
						wireConvertBack(b, message)
					}
					b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*lines), "ns/line")
					b.ReportMetric(float64(len(wire))/float64(lines), "wire-B/line")
				})
			}
		})
	}
}

// batch is a batch of the shape as the SDK sends it: the entry of one source and the lines of its first batch.
func (s logShape) batch(tb testing.TB) Batch {
	tb.Helper()
	var b Batcher
	in := &Introduction{
		Source: 1, ID: "pod-1", Labels: []signals.Label{{Key: "pod", Value: "pod-1"}, {Key: "container", Value: "main"}},
		Subject: 1, NewSubject: &NewSubject{PluginID: "p", Subject: podSubject("pod-1")},
	}
	for i := range s.lines {
		content := s.content(i)
		if len(content) > signals.MaxBatchBytes {
			content = content[:signals.MaxBatchBytes]
		}
		line := NewLine(1, 1_767_225_600_123_456+int64(i), content, "", "", false)
		b.Add(line, LineCredit(len(content)), in, epoch)
		in = nil
	}
	batch, _ := b.Take()
	return batch
}

func frameOf(tb testing.TB, batch Batch) signals.Frame {
	tb.Helper()
	var num Numbering
	frame, err := batch.Frame(signals.Stream{Seq: 1}, &num)
	if err != nil {
		tb.Fatal(err)
	}
	return frame
}

func wireConvert(b *testing.B, batch Batch) {
	var message *signalspb.OpenOutput
	for b.Loop() {
		var num Numbering
		frame, err := batch.Frame(signals.Stream{Seq: 1}, &num)
		if err != nil {
			b.Fatal(err)
		}
		message = &signalspb.OpenOutput{Session: 1, Output: &signalspb.OpenOutput_Frame{Frame: frame.ToProto()}}
	}
	runtime.KeepAlive(message)
}

func wireMarshal(b *testing.B, message *signalspb.OpenOutput) {
	var buf []byte
	for b.Loop() {
		var err error
		if buf, err = proto.Marshal(message); err != nil {
			b.Fatal(err)
		}
	}
	runtime.KeepAlive(buf)
}

func wireUnmarshal(b *testing.B, wire []byte) {
	var decoded *signalspb.OpenOutput
	for b.Loop() {
		decoded = &signalspb.OpenOutput{}
		if err := proto.Unmarshal(wire, decoded); err != nil {
			b.Fatal(err)
		}
	}
	runtime.KeepAlive(decoded)
}

func wireConvertBack(b *testing.B, message *signalspb.OpenOutput) {
	var frame signals.Frame
	for b.Loop() {
		var err error
		if frame, err = signals.FromProto(message.GetFrame()); err != nil {
			b.Fatal(err)
		}
	}
	runtime.KeepAlive(&frame)
}
