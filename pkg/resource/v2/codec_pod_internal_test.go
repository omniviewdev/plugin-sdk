package resourcev2

import (
	"os"
	"testing"

	"google.golang.org/protobuf/proto"

	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

func TestProtoAdmissionSiblingDepthAndFailure(t *testing.T) {
	leaf := &resourcepb.Value{Selection: &resourcepb.Value_StringValue{StringValue: "ok"}}
	values := make([]*resourcepb.Value, MaxProtoDepth+1)
	for i := range values {
		values[i] = leaf
	}
	root := &resourcepb.Value{Selection: &resourcepb.Value_ListValue{
		ListValue: &resourcepb.ListValue{Values: values},
	}}
	if _, err := FromProtoValue(root); err != nil {
		t.Fatalf("sibling depth accumulated: %v", err)
	}
	values[len(values)-2] = &resourcepb.Value{Selection: &resourcepb.Value_StringValue{StringValue: "\xff"}}
	if _, err := FromProtoValue(root); ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("nested UTF-8 error lost before last sibling: %v", err)
	}
	values[len(values)-2] = root
	if _, err := FromProtoValue(root); ErrorCode(err) != "RESOURCE_LIMIT" {
		t.Fatalf("cyclic value escaped depth bound: %v", err)
	}
}

// First bad-image Pod in the Kubernetes plugin's pods-table.json capture
// (kind v1.35.0, managedFields removed).
func BenchmarkPodCodec(b *testing.B) {
	data, setupErr := os.ReadFile("testdata/codec-pod.json")
	if setupErr != nil {
		b.Fatal(setupErr)
	}
	v, setupErr := JSONToValue(data)
	if setupErr != nil {
		b.Fatal(setupErr)
	}
	p, setupErr := ToProtoValue(v)
	if setupErr != nil {
		b.Fatal(setupErr)
	}
	wire, setupErr := proto.Marshal(p)
	if setupErr != nil {
		b.Fatal(setupErr)
	}
	run := func(name string, fn func() error) {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if err := fn(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
	run("JSONToValue", func() error { _, err := JSONToValue(data); return err })
	run("Validate", func() error { return ValidateValue(v) })
	run("ToProto", func() error { _, err := ToProtoValue(v); return err })
	run("Marshal", func() error { _, err := proto.Marshal(p); return err })
	run("Unmarshal", func() error { return proto.Unmarshal(wire, new(resourcepb.Value)) })
	run("Admission", func() error { return admitProto(p) })
	run("FromProto", func() error { _, err := FromProtoValue(p); return err })
}
