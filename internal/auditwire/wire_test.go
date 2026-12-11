package auditwire

import (
	"bytes"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	pb "github.com/omniviewdev/plugin-sdk/proto/audit/v1"
)

func TestAuditWireDropsAdditiveFieldsButRefusesRequiredEnum(t *testing.T) {
	source := &pb.Source{Id: "one", Label: "known", Modes: []pb.Mode{pb.Mode_RESOURCE}}
	b, err := proto.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	b = protowire.AppendTag(b, 90, protowire.BytesType)
	b = protowire.AppendString(b, "unreviewed future payload")
	wire := protowire.AppendTag(nil, 1, protowire.VarintType)
	wire = protowire.AppendVarint(wire, 1)
	wire = append(protowire.AppendTag(wire, 2, protowire.BytesType), protowire.AppendBytes(nil, b)...)
	var reply pb.Description
	if err = decodeFixture(wire, &reply); err != nil || len(reply.Sources) != 1 || !proto.Equal(source, reply.Sources[0]) {
		t.Fatal("an additive optional field changed or remained in the decoded description")
	}
	b = protowire.AppendTag(b, 3, protowire.VarintType)
	b = protowire.AppendVarint(b, 99)
	wire = protowire.AppendBytes(protowire.AppendTag(nil, 2, protowire.BytesType), b)
	if err = decodeFixture(wire, &reply); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("unknown required mode returned %v", err)
	}
}

func TestAuditWireRejectsWidthAndConflictingSelectorsBeforeDecode(t *testing.T) {
	var request pb.QueryRequest
	wire := protowire.AppendBytes(protowire.AppendTag(nil, 8, protowire.BytesType), nil)
	wire = protowire.AppendBytes(protowire.AppendTag(wire, 10, protowire.BytesType), nil)
	if err := decodeFixture(wire, &request); status.Code(err) != codes.InvalidArgument || request.Selector != nil {
		t.Fatalf("contradictory selector passed to the generated decoder: %v", err)
	}
	wire = protowire.AppendBytes(protowire.AppendTag(nil, 12, protowire.BytesType), bytes.Repeat([]byte{1}, MaxCursorBytes+1))
	if err := decodeFixture(wire, &request); status.Code(err) != codes.InvalidArgument || request.Continuation != nil {
		t.Fatalf("oversized cursor passed to the generated decoder: %v", err)
	}
	wire = protowire.AppendBytes(protowire.AppendTag(nil, 90, protowire.BytesType), make([]byte, MaxRequestBytes))
	if err := decodeFixture(wire, &request); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("oversized frame returned %v", err)
	}
	var page pb.Page
	wire = nil
	for range MaxRows + 1 {
		wire = protowire.AppendBytes(protowire.AppendTag(wire, 5, protowire.BytesType), nil)
	}
	if err := decodeFixture(wire, &page); status.Code(err) != codes.InvalidArgument || page.Rows != nil {
		t.Fatalf("oversized row count reached generated decoder: %v", err)
	}
}

func TestAuditWireBoundsSetupBeforeDecode(t *testing.T) {
	var request pb.MaterializeRequest
	wire := protowire.AppendBytes(protowire.AppendTag(nil, 6, protowire.BytesType), bytes.Repeat([]byte{'a'}, MaxFilePathBytes+1))
	if err := decodeFixture(wire, &request); status.Code(err) != codes.InvalidArgument || request.FilePath != "" {
		t.Fatalf("oversized selected path reached generated decoder: %v", err)
	}
	var patch pb.Materialization
	wire = nil
	for range MaxSetupOverrides + 1 {
		wire = protowire.AppendBytes(protowire.AppendTag(wire, 1, protowire.BytesType), nil)
	}
	if err := decodeFixture(wire, &patch); status.Code(err) != codes.InvalidArgument || patch.Overrides != nil {
		t.Fatalf("oversized override count reached generated decoder: %v", err)
	}
}

func decodeFixture(wire []byte, message proto.Message) error {
	return Decode(mem.BufferSlice{mem.SliceBuffer(wire)}, message, FrameLimit(message.ProtoReflect().Descriptor()))
}
