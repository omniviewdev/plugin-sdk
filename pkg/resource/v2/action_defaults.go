package resourcev2

import (
	"maps"
	"slices"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

// fillDefaults gives the input of an admitted request the stated defaults of the declaration that admitted it.
func fillDefaults(request *ActionRequest, descriptor *sdkaction.Descriptor) {
	if descriptor != nil && descriptor.ParamsSchema != nil {
		root := sdkaction.SchemaProperty{Type: sdkaction.SchemaObject, Properties: descriptor.ParamsSchema.Properties}
		request.Input, _ = withDefaults(root, request.Input)
	}
}

// withDefaults is value with the stated Default of every property that it does not send, at any depth of the objects
// and lists that it does send, so that what a declaration states is what the handler acts on. An object that is not
// sent is not made. The value itself is not changed, and it reports whether anything was added.
func withDefaults(property sdkaction.SchemaProperty, value Value) (Value, bool) {
	switch {
	case value.Kind == valueKindMap:
		members := memberDefaults(property.Properties, value.Map)
		if members != nil {
			value.Map = members
			return value, true
		}
	case value.Kind == valueKindList && property.Items != nil:
		elements := elementDefaults(*property.Items, value.List)
		if elements != nil {
			value.List = elements
			return value, true
		}
	}
	return value, false
}

// memberDefaults is a copy of sent with the defaults added, and nil when there is none to add.
func memberDefaults(properties map[string]sdkaction.SchemaProperty, sent map[string]Value) map[string]Value {
	var members map[string]Value
	for name, property := range properties {
		member, ok := sent[name]
		if ok {
			member, ok = withDefaults(property, member)
		} else {
			member, ok = statedDefault(property)
		}
		if !ok {
			continue
		}
		if members == nil {
			members = make(map[string]Value, len(sent)+1)
			maps.Copy(members, sent)
		}
		members[name] = member
	}
	return members
}

// elementDefaults is a copy of sent with the defaults added within its elements, and nil when there is none to add.
func elementDefaults(items sdkaction.SchemaProperty, sent []Value) []Value {
	var elements []Value
	for i := range sent {
		filled, added := withDefaults(items, sent[i])
		if !added {
			continue
		}
		if elements == nil {
			elements = slices.Clone(sent)
		}
		elements[i] = filled
	}
	return elements
}

// statedDefault is the default of a property as a Value. Admission of the declaration has refused one that is none.
func statedDefault(property sdkaction.SchemaProperty) (Value, bool) {
	if property.Default == nil {
		return Value{}, false
	}
	scalar, err := property.DefaultScalar()
	if err != nil {
		return Value{}, false
	}
	return Value{
		Kind: scalar.Kind, Bool: scalar.Bool, String: scalar.String, Int: scalar.Int, Uint: scalar.Uint,
		Double: scalar.Double, Timestamp: scalar.Timestamp, List: nil, Map: nil,
	}, true
}
