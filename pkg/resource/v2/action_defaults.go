package resourcev2

import (
	"maps"
	"slices"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

// FillActionDefaults is input with the stated Default of every property of the action's ParamsSchema that input does
// not send, at any depth of the objects and lists that it does send. It is what the SDK's Controller gives a
// handler, on a run, a preview and a stream. A host may show it, with what it added marked as a default, and sends
// input as it is. input is not changed; a nil descriptor, or one with no ParamsSchema, adds nothing. What the defaults
// add is held to the limits of a Value: an input that they take past one is refused.
func FillActionDefaults(descriptor *sdkaction.Descriptor, input Value) (Value, error) {
	if descriptor == nil || descriptor.ParamsSchema == nil {
		return input, nil
	}
	stated := statedDefaults(sdkaction.SchemaProperty{
		Type: sdkaction.SchemaObject, Properties: descriptor.ParamsSchema.Properties,
	})
	if stated == nil {
		return input, nil
	}
	var fill defaultFill
	filled, added := fill.value(stated, input)
	if !added {
		return input, nil
	}
	if fill.over() {
		return Value{}, limited("input with its defaults exceeds the value limits")
	}
	if err := ValidateValue(filled); err != nil {
		return Value{}, err
	}
	return filled, nil
}

// propertyDefaults are the stated defaults of a property and of those within it, each read once for a fill: the
// elements of a list share the one Value.
type propertyDefaults struct {
	value   *Value // of the property, when it is not sent
	members map[string]*propertyDefaults
	items   *propertyDefaults
}

// statedDefaults is nil for a property that states no default, at any depth. Admission of the declaration has refused
// a Default that is none.
func statedDefaults(property sdkaction.SchemaProperty) *propertyDefaults {
	var out propertyDefaults
	if property.Default != nil {
		if scalar, err := property.DefaultScalar(); err == nil {
			out.value = &Value{
				Kind: scalar.Kind, Bool: scalar.Bool, String: scalar.String, Int: scalar.Int, Uint: scalar.Uint,
				Double: scalar.Double, Timestamp: scalar.Timestamp, List: nil, Map: nil,
			}
		}
	}
	for name, member := range property.Properties {
		if within := statedDefaults(member); within != nil {
			if out.members == nil {
				out.members = make(map[string]*propertyDefaults)
			}
			out.members[name] = within
		}
	}
	if property.Items != nil {
		out.items = statedDefaults(*property.Items)
	}
	if out.value == nil && out.members == nil && out.items == nil {
		return nil
	}
	return &out
}

// defaultFill counts what a fill adds, and stops adding past the limits of a Value.
type defaultFill struct{ nodes, bytes int }

func (f *defaultFill) over() bool { return f.nodes > maxDomainNodes || f.bytes > maxDocumentBytes }

// value is sent with the defaults of what it does not send, so that what a declaration states is what the handler
// acts on. An object that is not sent is not made. sent is not changed, and it reports whether anything was added.
func (f *defaultFill) value(stated *propertyDefaults, sent Value) (Value, bool) {
	switch {
	case sent.Kind == valueKindMap:
		if members := f.members(stated.members, sent.Map); members != nil {
			sent.Map = members
			return sent, true
		}
	case sent.Kind == valueKindList && stated.items != nil:
		if elements := f.elements(stated.items, sent.List); elements != nil {
			sent.List = elements
			return sent, true
		}
	}
	return sent, false
}

// members is a copy of sent with the defaults added, and nil when there is none to add.
func (f *defaultFill) members(stated map[string]*propertyDefaults, sent map[string]Value) map[string]Value {
	var members map[string]Value
	for name, property := range stated {
		member, ok := sent[name]
		switch {
		case ok:
			member, ok = f.value(property, member)
		case property.value != nil && !f.over():
			member, ok = *property.value, true
			f.nodes++
			f.bytes += len(member.String)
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

// elements is a copy of sent with the defaults added within its elements, and nil when there is none to add.
func (f *defaultFill) elements(stated *propertyDefaults, sent []Value) []Value {
	var elements []Value
	for i := 0; i < len(sent) && !f.over(); i++ {
		filled, added := f.value(stated, sent[i])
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
