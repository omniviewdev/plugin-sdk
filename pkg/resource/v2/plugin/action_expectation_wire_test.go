package plugin

import (
	"bytes"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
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

func TestRawActionAffectedFrameAdmission(t *testing.T) {
	descriptor := (&resourcepb.ActionStreamEvent{}).ProtoReflect().Descriptor()
	event := func(typ string) []byte {
		data := protowire.AppendTag(nil, 1, protowire.VarintType)
		data = protowire.AppendVarint(data, uint64(contract.ResourceWire))
		data = protowire.AppendTag(data, 2, protowire.BytesType)
		return protowire.AppendString(data, typ)
	}
	appendAffected := func(data, raw []byte) []byte {
		data = protowire.AppendTag(data, 7, protowire.BytesType)
		return protowire.AppendBytes(data, raw)
	}
	if err := ValidateWire(event("progress"), descriptor); err != nil {
		t.Fatalf("an old event without affected_json was rejected: %v", err)
	}

	valid := []byte(`{"sequence":1,"resources":[],"final":true}`)
	if err := ValidateWire(appendAffected(event("affected"), valid), descriptor); err != nil {
		t.Fatalf("valid watermark was rejected: %v", err)
	}
	atLimit := append(bytes.Repeat([]byte{' '}, sdkaction.MaxAffectedFrameBytes-len(valid)), valid...)
	if err := ValidateWire(appendAffected(event("affected"), atLimit), descriptor); err != nil {
		t.Fatalf("a valid watermark at the byte limit was rejected: %v", err)
	}

	for _, tc := range []struct {
		name string
		raw  []byte
		code string
	}{
		{name: "explicitly empty bytes", code: "INVALID_REQUEST"},
		{name: "null frame", raw: []byte(`null`), code: "INVALID_REQUEST"},
		{name: "null resources", raw: []byte(`{"sequence":1,"resources":null,"final":true}`), code: "INVALID_REQUEST"},
		{name: "duplicate member", raw: []byte(`{"sequence":1,"sequence":2,"resources":[],"final":true}`), code: "INVALID_REQUEST"},
		{name: "invalid UTF-8", raw: []byte{'{', 0xff, '}'}, code: "INVALID_REQUEST"},
		{name: "trailing JSON", raw: append(bytes.Clone(valid), []byte(`{}`)...), code: "INVALID_REQUEST"},
		{name: "oversized", raw: append(bytes.Clone(atLimit), ' '), code: "RESOURCE_LIMIT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frame := appendAffected(event("affected"), tc.raw)
			if err := ValidateWire(frame, descriptor); resourcev2.ErrorCode(err) != tc.code {
				t.Fatalf("got %v, want %s", err, tc.code)
			}
		})
	}

	// Check both field orders, including empty scalars whose explicit presence
	// would disappear during generated decoding.
	data := protowire.AppendVarint(protowire.AppendTag(nil, 2, protowire.VarintType), 1)
	for _, tc := range []struct {
		name   string
		number protowire.Number
		value  []byte
	}{
		{name: "data", number: 3, value: data},
		{name: "empty error_code", number: 4},
		{name: "empty activity_json", number: 5},
		{name: "empty error_message", number: 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			appendOther := func(frame []byte) []byte {
				return protowire.AppendBytes(protowire.AppendTag(frame, tc.number, protowire.BytesType), tc.value)
			}
			for _, frame := range [][]byte{
				appendOther(appendAffected(event("affected"), valid)),
				appendAffected(appendOther(event("affected")), valid),
			} {
				if err := ValidateWire(frame, descriptor); resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
					t.Fatalf("mixed affected frame %x: got %v, want INVALID_REQUEST", frame, err)
				}
			}
		})
	}

	duplicate := appendAffected(appendAffected(event("affected"), valid), valid)
	if err := ValidateWire(duplicate, descriptor); resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("duplicate affected_json: got %v, want INVALID_REQUEST", err)
	}
}
