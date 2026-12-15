package signals_test

import (
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// codecBenchCases are the frames of BenchmarkFrameBuildValidate (S0's dataset: values of 17 digits, a step of 15
// seconds, and off a grid a jitter of (i%7)*137 ms), with the series again for a dataset of three decimals, which is
// the one that the window budgets are stated for. A case is built once, and the benchmark measures the codec.
func codecBenchCases(b *testing.B) []codecBenchCase {
	b.Helper()
	cases := benchCases()
	out := make([]codecBenchCase, 0, len(cases)+2)
	for _, tc := range cases {
		out = append(out, codecBenchCase{name: tc.name, rows: tc.rows, frame: tc.build(b)})
	}
	return append(out,
		codecBenchCase{
			name: "series-10000-grid-3-decimals", rows: signals.MaxPoints,
			frame: codecSeries(b, signals.MaxPoints, true, threeDecimals),
		},
		codecBenchCase{
			name: "series-10000-irregular-3-decimals", rows: signals.MaxPoints,
			frame: codecSeries(b, signals.MaxPoints, false, threeDecimals),
		})
}

// codecBenchCase is a frame that a codec benchmark measures, and the number of rows that it reports its sizes by.
type codecBenchCase struct {
	name  string
	rows  int
	frame signals.Frame
}

// BenchmarkFrameProto is the cost of the protobuf wire of a frame of the largest size of each kind: ToProto and the
// marshal of the message, and the unmarshal of the bytes and FromProto. It reports the size of the message, in
// kibibytes and in bytes a row (proto-KiB and proto-B/point), as the window JSON benchmark does.
//
//	go test ./pkg/signals -run '^$' -bench '^BenchmarkFrameProto$' -benchmem -count 5 -benchtime 500ms
func BenchmarkFrameProto(b *testing.B) {
	for _, tc := range codecBenchCases(b) {
		data := marshal(b, tc.frame.ToProto())
		b.Run(tc.name+"/marshal", func(b *testing.B) {
			b.ReportAllocs()
			options := proto.MarshalOptions{}
			for b.Loop() {
				if _, err := options.Marshal(tc.frame.ToProto()); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(len(data))/1024, "proto-KiB")
			b.ReportMetric(float64(len(data))/float64(tc.rows), "proto-B/point")
		})
		b.Run(tc.name+"/unmarshal", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var msg signalspb.Frame
				if err := proto.Unmarshal(data, &msg); err != nil {
					b.Fatal(err)
				}
				if _, err := signals.FromProto(&msg); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(len(data))/1024, "proto-KiB")
			b.ReportMetric(float64(len(data))/float64(tc.rows), "proto-B/point")
		})
	}
}

// BenchmarkFrameWindowJSON is the cost of the window JSON of a frame of the largest size of each kind: the encoder,
// which is what the host does for every frame that it sends to a window, and the decoder, which a Go consumer uses.
// It reports the size of the document as S0's benchmark of the window does: json-KiB and json-B/point.
//
//	go test ./pkg/signals -run '^$' -bench '^BenchmarkFrameWindowJSON$' -benchmem -count 5 -benchtime 500ms
func BenchmarkFrameWindowJSON(b *testing.B) {
	for _, tc := range codecBenchCases(b) {
		data := jsonOf(b, tc.frame)
		report := func(b *testing.B) {
			b.ReportMetric(float64(len(data))/1024, "json-KiB")
			b.ReportMetric(float64(len(data))/float64(tc.rows), "json-B/point")
		}
		b.Run(tc.name+"/encode", func(b *testing.B) {
			b.ReportAllocs()
			buffer := make([]byte, 0, len(data))
			for b.Loop() {
				if _, err := tc.frame.AppendJSON(buffer); err != nil {
					b.Fatal(err)
				}
			}
			report(b)
		})
		b.Run(tc.name+"/decode", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := signals.FromJSON(data); err != nil {
					b.Fatal(err)
				}
			}
			report(b)
		})
	}
}
