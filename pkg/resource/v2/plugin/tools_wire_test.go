package plugin

import (
	"strings"
	"testing"

	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/mem"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	activitypb "github.com/omniviewdev/plugin-sdk/proto/v1/activity"
	credentialpb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
	hostpb "github.com/omniviewdev/plugin-sdk/proto/v1/hostconnections"
	toolspb "github.com/omniviewdev/plugin-sdk/proto/v1/tools"
)

func TestToolsV3RawWireAdmission(t *testing.T) {
	call := (&toolspb.CallToolRequest{}).ProtoReflect().Descriptor()
	response := (&toolspb.CallToolResponse{}).ProtoReflect().Descriptor()
	if call.ParentFile().Package() != "omniview.sdk.tools.v3" {
		t.Fatal("tools namespace is not v3")
	}
	version := protowire.AppendTag(nil, 4, protowire.VarintType)
	version = protowire.AppendVarint(version, 3)
	digest := bytesField(6, []byte(strings.Repeat("a", 64)))
	route := protowire.AppendTag(nil, 1, protowire.BytesType)
	route = protowire.AppendString(route, "connection")
	duplicateRoute := append(append([]byte{}, route...), route...)
	nested := protowire.AppendTag(nil, 3, protowire.BytesType)
	nested = protowire.AppendBytes(nested, duplicateRoute)
	unknown := protowire.AppendTag(nil, 100, protowire.VarintType)
	unknown = protowire.AppendVarint(unknown, 0)
	invalidBool := protowire.AppendTag(nil, 3, protowire.VarintType)
	duplicateBool := protowire.AppendTag(nil, 3, protowire.VarintType)
	duplicateBool = protowire.AppendVarint(duplicateBool, 0)
	duplicateBool = append(duplicateBool, duplicateBool...)
	invalidBool = protowire.AppendVarint(invalidBool, 2)
	for _, tc := range []struct {
		name       string
		data       []byte
		descriptor protoreflect.MessageDescriptor
		code       string
	}{
		{"duplicate version", append(append([]byte{}, version...), version...), call, "INVALID_REQUEST"},
		{"duplicate route", nested, call, "INVALID_REQUEST"},
		{"duplicate descriptor digest", append(append([]byte{}, digest...), digest...), call, "INVALID_REQUEST"},
		{"invalid descriptor digest UTF-8", bytesField(6, []byte{255}), call, "INVALID_REQUEST"},
		{"unknown field", unknown, call, "UNSUPPORTED"},
		{"invalid response bool", invalidBool, response, "INVALID_REQUEST"},
		{"duplicate response bool", duplicateBool, response, "INVALID_REQUEST"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateWire(tc.data, tc.descriptor); resourcev2.ErrorCode(err) != tc.code {
				t.Fatalf("tools wire admission = %v, want %s", err, tc.code)
			}
		})
	}
	if err := ValidateWire(digest, call); err != nil {
		t.Fatal(err)
	}
	for _, value := range []uint64{0, 1} {
		data := protowire.AppendTag(nil, 3, protowire.VarintType)
		data = protowire.AppendVarint(data, value)
		if err := ValidateWire(data, response); err != nil {
			t.Fatal(err)
		}
	}
}

func TestToolsCatalogEntryLimitBeforeDecode(t *testing.T) {
	entry := bytesField(1, nil)
	overLimit := toolspb.MaxCatalogDescriptors + 1
	frame := make([]byte, 0, 2+overLimit*len(entry))
	frame = protowire.AppendVarint(protowire.AppendTag(frame, 2, protowire.VarintType), 3)
	for range overLimit {
		frame = append(frame, entry...)
	}

	var out toolspb.ListToolsResponse
	if err := ValidateWire(frame[:len(frame)-len(entry)], out.ProtoReflect().Descriptor()); err != nil {
		t.Fatalf("catalog with exactly %d entries rejected: %v", toolspb.MaxCatalogDescriptors, err)
	}
	envelope := NewTransportEnvelope(&out, false)
	err := encoding.GetCodecV2("proto").Unmarshal(mem.BufferSlice{mem.SliceBuffer(frame)}, envelope)
	if err != nil {
		t.Fatal(err)
	}
	if err := envelope.AdmissionError(); resourcev2.ErrorCode(err) != "RESOURCE_LIMIT" {
		t.Fatalf("catalog with %d entries: got %v, want RESOURCE_LIMIT", overLimit, err)
	}
	if len(out.GetDescriptorsJson()) != 0 || out.GetContractVersion() != 0 {
		t.Fatal("over-budget catalog reached protobuf decoding")
	}
}

// Registering another strict namespace must not impose its version, byte
// ceiling, required fields or unknown-field policy on a sibling package.
func TestCredentialAdmissionLeavesSiblingLanesUnchanged(t *testing.T) {
	unknown := []byte{120, 1}
	for _, tc := range []struct {
		name   string
		target proto.Message
		data   []byte
		ok     bool
	}{
		{"tools version stays independent", &toolspb.ListToolsRequest{}, []byte{8, 3}, true},
		{"tools still rejects unknown", &toolspb.ListToolsRequest{}, unknown, false},
		{"host callback still rejects unknown", &hostpb.CallRequest{}, unknown, false},
		{"host callback needs no credential version", &hostpb.CallRequest{}, nil, true},
		{"activity still accepts unknown", &activitypb.BindRequest{}, unknown, true},
		{"tools retains larger byte budget", &toolspb.CallToolRequest{}, bytesField(2, make([]byte, (1<<20)+1)), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := encoding.GetCodecV2("proto").Unmarshal(mem.BufferSlice{mem.SliceBuffer(tc.data)}, tc.target)
			if (err == nil) != tc.ok {
				t.Fatalf("sibling admission changed: %v", err)
			}
		})
	}
}

func TestCredentialEnvelopeCannotSelectLegacyAdmission(t *testing.T) {
	codec := encoding.GetCodecV2("proto")
	wrong := mem.BufferSlice{mem.SliceBuffer([]byte{8, 2})}
	for _, e := range []*TransportEnvelope{
		NewTransportEnvelope(&credentialpb.Version{}, true),
		NewUtilityTransportEnvelope(&credentialpb.Version{}, func([]byte) error { return nil }),
	} {
		if err := codec.Unmarshal(wrong, e); err != nil || e.AdmissionError() == nil {
			t.Fatalf("legacy wrapper did not retain credential version refusal: %v", err)
		}
	}
}

func TestCredentialDepthBudget(t *testing.T) {
	// The v1 descriptor graph is acyclic and shallower than the ceiling. Start
	// the shared raw walk at the last admitted depth to exercise its actual boundary.
	b := wireBudget{credential: true}
	d := (&credentialpb.Version{}).ProtoReflect().Descriptor()
	for _, depth := range []int{credentialwire.MaxDepth, credentialwire.MaxDepth + 1} {
		err := b.message([]byte{8, 1}, d, depth)
		if (err == nil) != (depth == credentialwire.MaxDepth) {
			t.Fatalf("unexpected credential nesting verdict at depth %d", depth)
		}
	}
}
