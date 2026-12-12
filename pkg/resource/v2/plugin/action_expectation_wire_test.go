package plugin

import (
	"testing"

	"google.golang.org/protobuf/encoding/protowire"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

func TestRawActionExpectedDescriptorPresence(t *testing.T) {
	descriptor := (&resourcepb.ActionInput{}).ProtoReflect().Descriptor()
	target := protowire.AppendTag(nil, 5, protowire.BytesType)
	target = protowire.AppendBytes(target, nil)
	valid := []byte(`{"id":"run","scope":"type","streaming":false,"effect":"read"}`)
	frame := func(raw []byte) []byte {
		data := protowire.AppendTag(append([]byte{}, target...), 6, protowire.BytesType)
		return protowire.AppendBytes(data, raw)
	}
	if err := ValidateWire(frame(valid), descriptor); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		"",
		`null`,
		`{}`,
		`{"id":"run","scope":"type","streaming":false}`,
		`{"id":"run","scope":"type","effect":"read"}`,
		`{"id":"run","id":"other","scope":"type","streaming":false,"effect":"read"}`,
		`{"id":"run","scope":"type","streaming":false,"effect":"read","extra":0}`,
	} {
		if err := ValidateWire(frame([]byte(raw)), descriptor); resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
			t.Fatalf("malformed expectation %q: got %v, want INVALID_REQUEST", raw, err)
		}
	}
	duplicate := protowire.AppendTag(frame(valid), 6, protowire.BytesType)
	duplicate = protowire.AppendBytes(duplicate, valid)
	if err := ValidateWire(duplicate, descriptor); resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("duplicate expected descriptor: got %v, want INVALID_REQUEST", err)
	}
}
