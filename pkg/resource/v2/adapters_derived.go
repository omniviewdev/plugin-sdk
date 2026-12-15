package resourcev2

import (
	"sort"

	"google.golang.org/protobuf/encoding/protowire"

	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

func toFactFields(fields []FactField) []*resourcepb.FactField {
	if len(fields) == 0 {
		return nil
	}
	p := make([]*resourcepb.FactField, len(fields))
	for i, f := range fields {
		p[i] = &resourcepb.FactField{Name: f.Name, Kind: string(f.Kind), Description: f.Description, Track: string(f.Track)}
	}
	return p
}

func (d *adapterDecoder) factFields(p []*resourcepb.FactField) []FactField {
	if len(p) == 0 {
		return nil
	}
	if len(p) > MaxFactFields {
		d.err = limited("declared fact limit")
		return nil
	}
	fields := make([]FactField, len(p))
	for i, f := range p {
		if f == nil {
			d.fail("missing fact field")
			return nil
		}
		fields[i] = FactField{Name: f.GetName(), Kind: FactKind(f.GetKind()), Description: f.GetDescription(), Track: FactTrack(f.GetTrack())}
	}
	return fields
}

func copyLinkRelations(p []string) []string {
	if len(p) == 0 {
		return nil
	}
	return copyStrings(p)
}

func toFactValue(v FactValue) *resourcepb.FactValue {
	p := &resourcepb.FactValue{}
	switch v.Kind() {
	case FactKindString:
		p.Value = &resourcepb.FactValue_StringValue{StringValue: *v.String}
	case FactKindStrings:
		p.Value = &resourcepb.FactValue_StringsValue{StringsValue: &resourcepb.FactStrings{Values: copyStrings(v.Strings)}}
	case FactKindStringMap:
		keys := make([]string, 0, len(v.StringMap))
		for key := range v.StringMap {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		entries := make([]*resourcepb.FactMapEntry, len(keys))
		for i, key := range keys {
			entries[i] = &resourcepb.FactMapEntry{Key: key, Value: v.StringMap[key]}
		}
		p.Value = &resourcepb.FactValue_StringMapValue{StringMapValue: &resourcepb.FactStringMap{Entries: entries}}
	case FactKindBool:
		p.Value = &resourcepb.FactValue_BoolValue{BoolValue: *v.Bool}
	case FactKindNumber:
		p.Value = &resourcepb.FactValue_NumberValue{NumberValue: *v.Number}
	}
	return p
}

func (d *adapterDecoder) factValue(p *resourcepb.FactValue) FactValue {
	if p == nil {
		d.fail("missing fact value")
		return FactValue{}
	}
	switch x := p.GetValue().(type) {
	case *resourcepb.FactValue_StringValue:
		if x == nil {
			d.fail("missing fact string")
			return FactValue{}
		}
		s := x.StringValue
		return FactValue{String: &s}
	case *resourcepb.FactValue_StringsValue:
		if x == nil || x.StringsValue == nil {
			d.fail("missing fact strings")
			return FactValue{}
		}
		if len(x.StringsValue.GetValues()) > MaxFactListItems {
			d.err = limited("fact list limit")
			return FactValue{}
		}
		return FactValue{Strings: copyStrings(x.StringsValue.GetValues())}
	case *resourcepb.FactValue_StringMapValue:
		if x == nil || x.StringMapValue == nil {
			d.fail("missing fact string map")
			return FactValue{}
		}
		entries := x.StringMapValue.GetEntries()
		if len(entries) > MaxFactMapEntries {
			d.err = limited("fact map limit")
			return FactValue{}
		}
		values := make(map[string]string, len(entries))
		for _, entry := range entries {
			if entry == nil {
				d.fail("missing fact map entry")
				return FactValue{}
			}
			if _, ok := values[entry.GetKey()]; ok {
				d.fail("duplicate fact map key")
				return FactValue{}
			}
			values[entry.GetKey()] = entry.GetValue()
		}
		return FactValue{StringMap: values}
	case *resourcepb.FactValue_BoolValue:
		if x == nil {
			d.fail("missing fact bool")
			return FactValue{}
		}
		b := x.BoolValue
		return FactValue{Bool: &b}
	case *resourcepb.FactValue_NumberValue:
		if x == nil {
			d.fail("missing fact number")
			return FactValue{}
		}
		n := x.NumberValue
		return FactValue{Number: &n}
	default:
		d.fail("missing fact value selection")
		return FactValue{}
	}
}

// toFactEntries orders entries by name so equal facts encode identically.
func toFactEntries(facts map[string]FactValue) []*resourcepb.FactEntry {
	if len(facts) == 0 {
		return nil
	}
	names := make([]string, 0, len(facts))
	for name := range facts {
		names = append(names, name)
	}
	sort.Strings(names)
	entries := make([]*resourcepb.FactEntry, len(names))
	for i, name := range names {
		entries[i] = &resourcepb.FactEntry{Name: name, Value: toFactValue(facts[name])}
	}
	return entries
}

func (d *adapterDecoder) factEntries(entries []*resourcepb.FactEntry) map[string]FactValue {
	if len(entries) == 0 || d.err != nil {
		return nil
	}
	if len(entries) > MaxDerivedFacts {
		d.err = limited("derived fact limit")
		return nil
	}
	facts := make(map[string]FactValue, len(entries))
	for _, entry := range entries {
		if entry == nil {
			d.fail("missing fact entry")
			return nil
		}
		if _, ok := facts[entry.GetName()]; ok {
			d.fail("duplicate derived fact")
			return nil
		}
		facts[entry.GetName()] = d.factValue(entry.GetValue())
	}
	return facts
}

func toDerivedFacts(v DerivedFacts) *resourcepb.DerivedFacts {
	p := &resourcepb.DerivedFacts{Facts: toFactEntries(v.Facts)}
	if len(v.Parts) != 0 {
		p.Parts = make([]*resourcepb.DerivedPart, len(v.Parts))
		for i := range v.Parts {
			part := &v.Parts[i]
			p.Parts[i] = &resourcepb.DerivedPart{Category: part.Category, Name: part.Name, Facts: toFactEntries(part.Facts)}
		}
	}
	if len(v.Links) != 0 {
		p.Links = make([]*resourcepb.DerivedLink, len(v.Links))
		for i := range v.Links {
			link := &v.Links[i]
			p.Links[i] = &resourcepb.DerivedLink{
				Relation: link.Relation, Direction: string(link.Direction), Target: toResourceReference(link.Target),
				Uid: link.UID, Facts: toFactEntries(link.Facts),
			}
		}
	}
	return p
}

func (d *adapterDecoder) derivedFacts(p *resourcepb.DerivedFacts) DerivedFacts {
	v := DerivedFacts{Facts: d.factEntries(p.GetFacts())}
	parts, links := p.GetParts(), p.GetLinks()
	if len(parts) > MaxDerivedParts {
		d.err = limited("derived part limit")
		return DerivedFacts{}
	}
	if len(links) > MaxDerivedLinks {
		d.err = limited("derived link limit")
		return DerivedFacts{}
	}
	if len(parts) != 0 {
		v.Parts = make([]DerivedPart, len(parts))
		for i, part := range parts {
			if part == nil {
				d.fail("missing derived part")
				return DerivedFacts{}
			}
			v.Parts[i] = DerivedPart{Category: part.GetCategory(), Name: part.GetName(), Facts: d.factEntries(part.GetFacts())}
		}
	}
	if len(links) != 0 {
		v.Links = make([]DerivedLink, len(links))
		for i, link := range links {
			if link == nil {
				d.fail("missing derived link")
				return DerivedFacts{}
			}
			v.Links[i] = DerivedLink{
				Relation: link.GetRelation(), Direction: EdgeDirection(link.GetDirection()), Target: d.reference(link.GetTarget()),
				UID: link.GetUid(), Facts: d.factEntries(link.GetFacts()),
			}
		}
	}
	return v
}

// decodeDerivedFacts decodes derived facts with a decoder of their own: facts
// that do not decode or fail their bounds are dropped, never the record or
// observation carrying them.
func decodeDerivedFacts(p *resourcepb.DerivedFacts) *DerivedFacts {
	if p == nil {
		return nil
	}
	d := &adapterDecoder{}
	v := d.derivedFacts(p)
	if d.err != nil || validateDerivedFacts(v) != nil {
		return nil
	}
	return &v
}

// DerivedWireSize reports the protobuf bytes of a DerivedFacts message body
// without encoding it, so a provider can budget the facts it attaches. It
// does not validate; an invalid value's size is meaningless.
func DerivedWireSize(v DerivedFacts) int {
	size := factEntriesWireSize(v.Facts)
	for i := range v.Parts {
		part := &v.Parts[i]
		size += messageFieldSize(stringFieldSize(part.Category) + stringFieldSize(part.Name) + factEntriesWireSize(part.Facts))
	}
	for i := range v.Links {
		link := &v.Links[i]
		size += messageFieldSize(stringFieldSize(link.Relation) + stringFieldSize(string(link.Direction)) +
			messageFieldSize(referenceWireSize(link.Target)) + stringFieldSize(link.UID) + factEntriesWireSize(link.Facts))
	}
	return size
}

func factEntriesWireSize(facts map[string]FactValue) int {
	size := 0
	for name, value := range facts {
		size += messageFieldSize(stringFieldSize(name) + messageFieldSize(factValueWireSize(value)))
	}
	return size
}

// derivedWireNodes counts the protobuf messages of a DerivedFacts message body.
func derivedWireNodes(v DerivedFacts) int {
	nodes := factEntriesWireNodes(v.Facts)
	for i := range v.Parts {
		nodes += 1 + factEntriesWireNodes(v.Parts[i].Facts)
	}
	for i := range v.Links {
		link := &v.Links[i]
		// DerivedLink, ResourceReference, ResourceAddress and its scope entries.
		nodes += 3 + len(link.Target.Address.Scope) + factEntriesWireNodes(link.Facts)
	}
	return nodes
}

func factEntriesWireNodes(facts map[string]FactValue) int {
	nodes := 0
	for _, value := range facts {
		nodes += 2 // FactEntry, FactValue
		if kind := value.Kind(); kind == FactKindStrings {
			nodes++
		} else if kind == FactKindStringMap {
			nodes += 1 + len(value.StringMap)
		}
	}
	return nodes
}

// factValueWireSize counts the oneof member even when it holds a zero value:
// protobuf encodes a set oneof scalar regardless of its value.
func factValueWireSize(v FactValue) int {
	switch v.Kind() {
	case FactKindString:
		return messageFieldSize(len(*v.String))
	case FactKindStrings:
		values := 0
		for _, s := range v.Strings {
			values += messageFieldSize(len(s))
		}
		return messageFieldSize(values)
	case FactKindStringMap:
		entries := 0
		for key, value := range v.StringMap {
			entries += messageFieldSize(stringFieldSize(key) + stringFieldSize(value))
		}
		return messageFieldSize(entries)
	case FactKindBool:
		return protobufBoolBytes
	case FactKindNumber:
		return protobufTagBytes + protowire.SizeFixed64()
	}
	return 0
}
