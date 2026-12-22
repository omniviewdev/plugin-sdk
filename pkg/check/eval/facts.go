package eval

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/operators"
	"cel.dev/cel-go/common/types"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// maxDimensions bounds the identity dimensions of a type, and its query dimensions, that are read as facts.
const maxDimensions = 64

// factsType names the object type of self.facts for a type whose facts are declared.
const factsType = "omniview.check.facts"

// The facts that a host derives for every object, beside one for each dimension of its type.
const (
	factName   = "name"
	factType   = "type"
	factLabels = "labels"
)

// Facts is the CEL declarations of the facts of a resource type. It does not change once built, so a host builds
// it once for a type and any number of checks share it.
type Facts struct {
	fields map[string]*types.Type
	key    string
}

// NewFacts returns the declarations of the facts of a resource type: name, type and labels, one string for each
// identity or query dimension, and the facts that the type declares. It returns nil, which leaves the facts
// dynamic, for a descriptor that names no type and for one that is past the bounds of the protocol.
func NewFacts(typ resourcev2.ResourceType) *Facts {
	dimensions := [...][]resourcev2.Dimension{typ.IdentityDimensions, typ.QueryDimensions}
	if typ.Type == "" || len(typ.Facts) > resourcev2.MaxFactFields ||
		len(dimensions[0]) > maxDimensions || len(dimensions[1]) > maxDimensions {
		return nil
	}
	fields := make(map[string]*types.Type, len(typ.Facts)+len(dimensions[0])+len(dimensions[1]))
	for i := range typ.Facts {
		if len(typ.Facts[i].Name) > resourcev2.MaxFactTextBytes {
			return nil
		}
		fields[typ.Facts[i].Name] = factCELType(typ.Facts[i].Kind)
	}
	// The host's own facts come before a declared fact of the same name, as they do when one is read.
	for _, list := range dimensions {
		for _, dimension := range list {
			if len(dimension.Name) > resourcev2.MaxFactTextBytes {
				return nil
			}
			fields[dimension.Name] = types.StringType
		}
	}
	fields[factName], fields[factType] = types.StringType, types.StringType
	fields[factLabels] = types.NewMapType(types.StringType, types.StringType)

	digest := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		// A digest takes every write.
		for _, part := range [...]string{name, "\x00", fields[name].String(), "\x00"} {
			digest.Write([]byte(part))
		}
	}
	return &Facts{fields: fields, key: "facts:" + hex.EncodeToString(digest.Sum(nil))}
}

// ContentKey names the declarations by their content, and is empty for a nil Facts. Two types that declare the
// same facts have the same key.
func (f *Facts) ContentKey() string {
	if f == nil {
		return ""
	}
	return f.key
}

func factCELType(kind resourcev2.FactKind) *types.Type {
	switch kind {
	case resourcev2.FactKindString:
		return types.StringType
	case resourcev2.FactKindStrings:
		return types.NewListType(types.StringType)
	case resourcev2.FactKindStringMap:
		return types.NewMapType(types.StringType, types.StringType)
	case resourcev2.FactKindBool:
		return types.BoolType
	case resourcev2.FactKindNumber:
		return types.DoubleType
	}
	return types.DynType
}

// factOperators lets an expression read a typed fact by its name in brackets and test for one with in, as it
// does with dynamic facts. A fact read in brackets has no type.
func factOperators() []cel.EnvOption {
	facts := cel.ObjectType(factsType)
	return []cel.EnvOption{
		cel.Function(operators.Index,
			cel.Overload("index_check_facts", []*cel.Type{facts, cel.StringType}, cel.DynType)),
		cel.Function(operators.In,
			cel.Overload("in_check_facts", []*cel.Type{cel.StringType, facts}, cel.BoolType)),
	}
}

// readAs returns the types of the facts with each number fact of the given type. A number fact is a double, which
// CEL compares with no whole number by equality, although the two compare at run time: so an expression is
// refused only when it has no type under any of the types that a number can be written as.
func (f *Facts) readAs(number *types.Type) map[string]*types.Type {
	out := maps.Clone(f.fields)
	for name, declared := range out {
		if declared == types.DoubleType {
			out[name] = number
		}
	}
	return out
}

// undeclared is the problem of a read of a fact that a type does not declare. The name is written only when it
// has the grammar of the name of a fact, so that the message holds no other text of the pack.
func undeclared(name string) string {
	if !isFactName(name) {
		return "the check reads a fact that the type does not declare"
	}
	return "the check reads the fact " + name + ", which the type does not declare"
}

// isFactName reports whether name matches [a-z][a-zA-Z0-9.]{0,63}.
func isFactName(name string) bool {
	if name == "" || len(name) > resourcev2.MaxFactNameBytes || name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for _, c := range []byte(name) {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.':
		default:
			return false
		}
	}
	return true
}
