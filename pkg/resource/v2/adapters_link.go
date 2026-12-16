package resourcev2

import (
	"slices"
	"strconv"

	"github.com/omniviewdev/plugin-sdk/pkg/link"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// toKeyFields encodes a type's key declarations. The result owns its storage.
func toKeyFields(v []link.KeyField) []*resourcepb.KeyField {
	if len(v) == 0 {
		return nil
	}
	p := make([]*resourcepb.KeyField, len(v))
	for i, f := range v {
		p[i] = &resourcepb.KeyField{
			Kind: f.Kind, Path: f.Path, Split: f.Split, Relationship: f.Relationship, When: toKeyCondition(f.When),
		}
	}
	return p
}

// toKeyCondition encodes the condition of a key field, which may be none. The result owns its storage.
func toKeyCondition(v *link.KeyCondition) *resourcepb.KeyCondition {
	if v == nil {
		return nil
	}
	return &resourcepb.KeyCondition{Path: v.Path, Values: slices.Clone(v.Values), Prefix: v.Prefix}
}

// keyCondition decodes the condition of a key field, which may be none, recording a violated bound in d. The result
// owns its storage.
func (d *adapterDecoder) keyCondition(p *resourcepb.KeyCondition) *link.KeyCondition {
	if p == nil {
		return nil
	}
	if len(p.GetValues()) > link.MaxConditionValues {
		d.err = limited("a key condition lists too many values")
		return nil
	}
	return &link.KeyCondition{Path: p.GetPath(), Values: slices.Clone(p.GetValues()), Prefix: p.GetPrefix()}
}

// keyFields decodes a type's key declarations, recording a violated bound in d. The
// result owns its storage.
func (d *adapterDecoder) keyFields(p []*resourcepb.KeyField) []link.KeyField {
	if len(p) == 0 {
		return nil
	}
	if len(p) > link.MaxKeyFieldsPerType {
		d.err = limited("a type declares too many keys")
		return nil
	}
	v := make([]link.KeyField, len(p))
	for i, f := range p {
		if f == nil {
			d.fail("missing key declaration")
			return nil
		}
		v[i] = link.KeyField{
			Kind: f.GetKind(), Path: f.GetPath(), Split: f.GetSplit(), Relationship: f.GetRelationship(),
			When: d.keyCondition(f.GetWhen()),
		}
		if d.err != nil {
			return nil
		}
	}
	return v
}

// toKeyKinds encodes the kinds a provider adds. The result owns its storage.
func toKeyKinds(v []link.KindSpec) []*resourcepb.KeyKind {
	if len(v) == 0 {
		return nil
	}
	p := make([]*resourcepb.KeyKind, len(v))
	for i, k := range v {
		p[i] = &resourcepb.KeyKind{
			Name:        k.Name,
			Form:        string(k.Form),
			Prefix:      k.Prefix,
			Cardinality: string(k.Cardinality),
			Strength:    string(k.Strength),
		}
	}
	return p
}

// keyKinds decodes the kinds a provider adds, recording a violated bound in d. The
// result owns its storage.
func (d *adapterDecoder) keyKinds(p []*resourcepb.KeyKind) []link.KindSpec {
	if len(p) == 0 {
		return nil
	}
	if len(p) > link.MaxKindSpecs {
		d.err = limited("a provider adds too many key kinds")
		return nil
	}
	v := make([]link.KindSpec, len(p))
	for i, k := range p {
		if k == nil {
			d.fail("missing key kind")
			return nil
		}
		v[i] = link.KindSpec{
			Name:        k.GetName(),
			Form:        link.Form(k.GetForm()),
			Prefix:      k.GetPrefix(),
			Cardinality: link.Cardinality(k.GetCardinality()),
			Strength:    link.Strength(k.GetStrength()),
		}
	}
	return v
}

// toConnectionKeys encodes the keys of a connection. The result owns its storage.
func toConnectionKeys(v []link.ConnectionKey) []*resourcepb.ConnectionKey {
	if len(v) == 0 {
		return nil
	}
	p := make([]*resourcepb.ConnectionKey, len(v))
	for i, k := range v {
		p[i] = &resourcepb.ConnectionKey{Kind: k.Kind, Value: k.Value}
	}
	return p
}

// connectionKeys decodes the keys of a connection, recording a violated bound in d.
// The result owns its storage.
func (d *adapterDecoder) connectionKeys(p []*resourcepb.ConnectionKey) []link.ConnectionKey {
	if len(p) == 0 {
		return nil
	}
	if len(p) > link.MaxConnectionKeys {
		d.err = limited("a connection declares too many keys")
		return nil
	}
	v := make([]link.ConnectionKey, len(p))
	for i, k := range p {
		if k == nil {
			d.fail("missing connection key")
			return nil
		}
		v[i] = link.ConnectionKey{Kind: k.GetKind(), Value: k.GetValue()}
	}
	return v
}

// catalogLinkDeclarations gathers what a catalog declares of keys, for the checks of
// package link.
func catalogLinkDeclarations(c *Catalog) link.Declarations {
	d := link.Declarations{Owner: c.Provider, Kinds: c.KeyKinds, Types: nil, Connection: c.ConnectionKeys}
	for i := range c.Types {
		if len(c.Types[i].Keys) == 0 {
			continue
		}
		if d.Types == nil {
			d.Types = make(map[string][]link.KeyField)
		}
		d.Types[c.Types[i].Type] = c.Types[i].Keys
	}
	return d
}

// ValidateKeys checks what a catalog declares of keys: the kinds it adds, the keys of
// each type and the keys of its connection (see link.Validate), and that the
// relationship of each reference is one of the vocabulary. A provider calls it in
// tests, and ValidateCatalog calls it.
func ValidateKeys(c Catalog) error {
	if err := link.Validate(catalogLinkDeclarations(&c)); err != nil {
		return invalid(err.Error())
	}
	for i := range c.Types {
		for j, f := range c.Types[i].Keys {
			if f.Relationship != "" && !RelationshipType(f.Relationship).Valid() {
				return invalid("key " + strconv.Itoa(j) + " of the type " + c.Types[i].Type +
					" has a relationship that is not one of the vocabulary")
			}
		}
	}
	return nil
}
