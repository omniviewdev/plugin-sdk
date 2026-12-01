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

// The requests that create or change a session have no legacy lane: their wire is admitted
// whole. What a plugin sends is read leniently, so that a plugin may add a field at any time.
func TestTheRequestsOfLogsV2AreStrictRootsAndItsRepliesAreNot(t *testing.T) {
	request := (&logsv2pb.CreateSessionRequest{}).ProtoReflect().Descriptor()
	update := (&logsv2pb.UpdateSelectionRequest{}).ProtoReflect().Descriptor()
	reply := (&logsv2pb.CreateSessionResponse{}).ProtoReflect().Descriptor()
	if err := ValidateWire(logsV2Create(t), request); err != nil {
		t.Fatalf("a valid request is refused: %v", err)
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
	// The update request is strict too: a field that restricts the selection must not be dropped.
	if !strictRoot(update) {
		t.Fatal("the update request is not a strict root")
	}
	if got := resourcev2.ErrorCode(ValidateWire(unknown, update)); got != "UNSUPPORTED" {
		t.Fatalf("a field the contract lacks in an update: %q", got)
	}
	// A reply is not: a plugin newer than its host may add a field to a session.
	if strictRoot(reply) {
		t.Fatal("the create reply is a strict root")
	}
}
