package plugin

import (
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
	logsv2pb "github.com/omniviewdev/plugin-sdk/proto/v2/logs"
)

func logsV2Create(t *testing.T) []byte {
	t.Helper()
	data, err := proto.Marshal(&logsv2pb.CreateSessionRequest{Origins: []*logsv2pb.SourceOrigin{{
		ResourceKey: "workload", ResourceId: "w",
		ResourceData: &resourcepb.Value{Selection: &resourcepb.Value_StringValue{StringValue: "body"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// The create messages of the logs contract v2 have no legacy lane: their wire is admitted
// whole, in both directions, and nothing else of that contract is.
func TestTheCreateMessagesOfLogsV2AreStrictRoots(t *testing.T) {
	request := (&logsv2pb.CreateSessionRequest{}).ProtoReflect().Descriptor()
	reply := (&logsv2pb.CreateSessionResponse{}).ProtoReflect().Descriptor()
	if err := ValidateWire(logsV2Create(t), request); err != nil {
		t.Fatalf("a valid request is refused: %v", err)
	}
	if err := ValidateWire(nil, reply); err != nil {
		t.Fatalf("an empty reply is refused: %v", err)
	}

	// A singular field twice (the limit), and a field the contract lacks.
	twice := protowire.AppendVarint(protowire.AppendTag(nil, 4, protowire.VarintType), 1)
	twice = append(twice, twice...)
	if got := resourcev2.ErrorCode(ValidateWire(twice, request)); got != "INVALID_REQUEST" {
		t.Fatalf("a singular field twice: %q", got)
	}
	unknown := protowire.AppendVarint(protowire.AppendTag(nil, 127, protowire.VarintType), 1)
	if got := resourcev2.ErrorCode(ValidateWire(unknown, request)); got != "UNSUPPORTED" {
		t.Fatalf("a field the contract lacks: %q", got)
	}
	// The other messages of the contract keep the generated decoding.
	other := (&logsv2pb.UpdateSelectionRequest{}).ProtoReflect().Descriptor()
	if strictRoot(other) {
		t.Fatal("the update request is a strict root")
	}
}
