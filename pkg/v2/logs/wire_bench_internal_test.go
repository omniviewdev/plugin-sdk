package logsv2

import (
	"runtime"
	"testing"

	"google.golang.org/protobuf/proto"

	logsv2pb "github.com/omniviewdev/plugin-sdk/proto/v2/logs"
)

// wireSession is the ID of a session as a plugin sends it: a UUID.
const wireSession = "9b1deb4d-3b7d-4bad-9bdd-2b0d7b3dcb6d"

// BenchmarkWire measures what a batch costs between the SDK's types and the bytes of the stream, for one batch of
// each shape of the comparison suite (a hundred lines, or one for the line of a mebibyte): the conversion to the
// generated messages (convert), the marshalling of those (marshal), the unmarshalling into new messages
// (unmarshal) and the conversion back to the SDK's types (convert-back), which is what a host does to a batch
// it receives. Each reports the time of a line, the bytes of the batch on the wire for a line (wire-B/line)
// and, as every benchmark does, the bytes and the allocations of the whole batch.
//
//	go test ./pkg/v2/logs -run '^$' -bench '^BenchmarkWire$' -benchtime 500ms -count 5
func BenchmarkWire(b *testing.B) {
	for _, step := range []string{"convert", "marshal", "unmarshal", "convert-back"} {
		b.Run(step, func(b *testing.B) {
			for _, shape := range logShapes() {
				out := &StreamOutput{SessionID: wireSession, Batch: shape.batch()}
				message := streamOutputToProto(out)
				wire, err := proto.Marshal(message)
				if err != nil {
					b.Fatal(err)
				}
				lines := len(out.Batch.Lines)
				b.Run(shape.name, func(b *testing.B) {
					b.SetBytes(int64(len(wire)))
					b.ReportAllocs()
					switch step {
					case "convert":
						wireConvert(b, out)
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

// The steps below keep the last result alive past their loop, so that the loop is not made away with.

// wireConvert is the "convert" step: the SDK's batch to the generated message.
func wireConvert(b *testing.B, out *StreamOutput) {
	var message *logsv2pb.StreamOutput
	for b.Loop() {
		message = streamOutputToProto(out)
	}
	runtime.KeepAlive(message)
}

// wireMarshal is the "marshal" step: the generated message to bytes.
func wireMarshal(b *testing.B, message *logsv2pb.StreamOutput) {
	var buf []byte
	for b.Loop() {
		var err error
		buf, err = proto.Marshal(message)
		if err != nil {
			b.Fatal(err)
		}
	}
	runtime.KeepAlive(buf)
}

// wireUnmarshal is the "unmarshal" step: bytes to a new generated message.
func wireUnmarshal(b *testing.B, wire []byte) {
	var decoded *logsv2pb.StreamOutput
	for b.Loop() {
		decoded = &logsv2pb.StreamOutput{}
		if err := proto.Unmarshal(wire, decoded); err != nil {
			b.Fatal(err)
		}
	}
	runtime.KeepAlive(decoded)
}

// wireConvertBack is the "convert-back" step: the generated message to the SDK's batch.
func wireConvertBack(b *testing.B, message *logsv2pb.StreamOutput) {
	var output StreamOutput
	for b.Loop() {
		output = streamOutputFromProto(message)
	}
	runtime.KeepAlive(&output)
}
