package plugin

import (
	"testing"

	"google.golang.org/protobuf/encoding/protowire"

	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// A connection or plugin action carries neither target on the wire, so raw
// admission allows none or one of them and refuses two.
func TestRawActionAllowsAtMostOneTarget(t *testing.T) {
	descriptor := (&resourcepb.ActionInput{}).ProtoReflect().Descriptor()
	reference := protowire.AppendTag(nil, 2, protowire.BytesType)
	reference = protowire.AppendBytes(reference, nil)
	typeTarget := protowire.AppendTag(nil, 5, protowire.BytesType)
	typeTarget = protowire.AppendBytes(typeTarget, nil)
	for _, data := range [][]byte{nil, reference, typeTarget} {
		if err := ValidateWire(data, descriptor); err != nil {
			t.Fatal(err)
		}
	}
	both := append(append([]byte{}, reference...), typeTarget...)
	if err := ValidateWire(both, descriptor); err == nil {
		t.Fatal("accepted ambiguous raw action target")
	}
}
