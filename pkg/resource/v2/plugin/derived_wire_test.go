package plugin

import (
	"fmt"
	"testing"

	"google.golang.org/protobuf/proto"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// Derived facts are bounded on the raw wire, before generated decoding
// allocates them.
func TestValidateWireBoundsDerivedFacts(t *testing.T) {
	entries := func(n int) []*resourcepb.FactEntry {
		out := make([]*resourcepb.FactEntry, n)
		for i := range out {
			out[i] = &resourcepb.FactEntry{Name: fmt.Sprint("f", i), Value: &resourcepb.FactValue{Value: &resourcepb.FactValue_BoolValue{BoolValue: true}}}
		}
		return out
	}
	value := func(v *resourcepb.FactValue) []*resourcepb.FactEntry {
		return []*resourcepb.FactEntry{{Name: "f", Value: v}}
	}
	strings := func(n int) *resourcepb.FactValue {
		return &resourcepb.FactValue{Value: &resourcepb.FactValue_StringsValue{StringsValue: &resourcepb.FactStrings{Values: make([]string, n)}}}
	}
	stringMap := func(n int) *resourcepb.FactValue {
		m := &resourcepb.FactStringMap{}
		for i := range n {
			m.Entries = append(m.Entries, &resourcepb.FactMapEntry{Key: fmt.Sprint("k", i)})
		}
		return &resourcepb.FactValue{Value: &resourcepb.FactValue_StringMapValue{StringMapValue: m}}
	}
	parts := func(n, facts int) []*resourcepb.DerivedPart {
		out := make([]*resourcepb.DerivedPart, n)
		for i := range out {
			out[i] = &resourcepb.DerivedPart{Category: "container", Name: fmt.Sprint("c", i), Facts: entries(facts)}
		}
		return out
	}
	links := func(n, facts int) []*resourcepb.DerivedLink {
		out := make([]*resourcepb.DerivedLink, n)
		for i := range out {
			out[i] = &resourcepb.DerivedLink{Relation: "member_of", Direction: "incoming", Facts: entries(facts)}
		}
		return out
	}
	observation := (&resourcepb.SourceObservation{}).ProtoReflect().Descriptor()
	record := (&resourcepb.Record{}).ProtoReflect().Descriptor()
	resourceType := (&resourcepb.ResourceType{}).ProtoReflect().Descriptor()
	fields := func(n int) []*resourcepb.FactField {
		out := make([]*resourcepb.FactField, n)
		for i := range out {
			out[i] = &resourcepb.FactField{Name: fmt.Sprint("f", i), Kind: "bool"}
		}
		return out
	}
	cases := []struct {
		name          string
		within, above proto.Message
	}{
		{"facts", &resourcepb.SourceObservation{Derived: &resourcepb.DerivedFacts{Facts: entries(resourcev2.MaxDerivedFacts)}}, &resourcepb.SourceObservation{Derived: &resourcepb.DerivedFacts{Facts: entries(resourcev2.MaxDerivedFacts + 1)}}},
		{"parts", &resourcepb.SourceObservation{Derived: &resourcepb.DerivedFacts{Parts: parts(resourcev2.MaxDerivedParts, 0)}}, &resourcepb.SourceObservation{Derived: &resourcepb.DerivedFacts{Parts: parts(resourcev2.MaxDerivedParts+1, 0)}}},
		{"part facts", &resourcepb.SourceObservation{Derived: &resourcepb.DerivedFacts{Parts: parts(1, resourcev2.MaxDerivedFacts)}}, &resourcepb.SourceObservation{Derived: &resourcepb.DerivedFacts{Parts: parts(1, resourcev2.MaxDerivedFacts+1)}}},
		{"links", &resourcepb.SourceObservation{Derived: &resourcepb.DerivedFacts{Links: links(resourcev2.MaxDerivedLinks, 0), Parts: parts(resourcev2.MaxDerivedParts, 0), Facts: entries(resourcev2.MaxDerivedFacts)}}, &resourcepb.SourceObservation{Derived: &resourcepb.DerivedFacts{Links: links(resourcev2.MaxDerivedLinks+1, 0)}}},
		{"link facts", &resourcepb.SourceObservation{Derived: &resourcepb.DerivedFacts{Links: links(1, resourcev2.MaxDerivedFacts)}}, &resourcepb.SourceObservation{Derived: &resourcepb.DerivedFacts{Links: links(1, resourcev2.MaxDerivedFacts+1)}}},
		{"strings", &resourcepb.SourceObservation{Derived: &resourcepb.DerivedFacts{Facts: value(strings(resourcev2.MaxFactListItems))}}, &resourcepb.SourceObservation{Derived: &resourcepb.DerivedFacts{Facts: value(strings(resourcev2.MaxFactListItems + 1))}}},
		{"string map", &resourcepb.SourceObservation{Derived: &resourcepb.DerivedFacts{Facts: value(stringMap(resourcev2.MaxFactMapEntries))}}, &resourcepb.SourceObservation{Derived: &resourcepb.DerivedFacts{Facts: value(stringMap(resourcev2.MaxFactMapEntries + 1))}}},
		{"record", &resourcepb.Record{Derived: &resourcepb.DerivedFacts{Links: links(resourcev2.MaxDerivedLinks, 0)}}, &resourcepb.Record{Derived: &resourcepb.DerivedFacts{Links: links(resourcev2.MaxDerivedLinks+1, 0)}}},
		{"declared facts", &resourcepb.ResourceType{Facts: fields(resourcev2.MaxFactFields)}, &resourcepb.ResourceType{Facts: fields(resourcev2.MaxFactFields + 1)}},
		{"declared links", &resourcepb.ResourceType{Links: make([]string, resourcev2.MaxLinkRelations), Facts: fields(resourcev2.MaxFactFields)}, &resourcepb.ResourceType{Links: make([]string, resourcev2.MaxLinkRelations+1)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			descriptor := observation
			switch tc.within.(type) {
			case *resourcepb.Record:
				descriptor = record
			case *resourcepb.ResourceType:
				descriptor = resourceType
			}
			within, err := proto.Marshal(tc.within)
			if err != nil {
				t.Fatal(err)
			}
			if err := ValidateWire(within, descriptor); err != nil {
				t.Fatalf("bounded message rejected: %v", err)
			}
			above, err := proto.Marshal(tc.above)
			if err != nil {
				t.Fatal(err)
			}
			if code := resourcev2.ErrorCode(ValidateWire(above, descriptor)); code != "RESOURCE_LIMIT" {
				t.Fatalf("unbounded message: error code %q", code)
			}
		})
	}
}
