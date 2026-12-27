package action

import (
	"slices"
	"strconv"
)

// MarshalJSON emits the explicit object root and retains exact bound lexemes.
func (s Schema) MarshalJSON() ([]byte, error) {
	budget, err := inspectSchema(s)
	if err != nil {
		return nil, err
	}
	return appendSchemaJSON(make([]byte, 0, budget.bytes), s.root(), true), nil
}

// MarshalJSON emits an admitted node, preserving explicit empty annotations.
func (p SchemaProperty) MarshalJSON() ([]byte, error) {
	var budget schemaBudget
	if err := budget.property(p, 1, nil); err != nil {
		return nil, err
	}
	return appendSchemaJSON(make([]byte, 0, budget.bytes), p, false), nil
}

// Write admitted nodes into one buffer. Nested MarshalJSON calls would copy
// each subtree again at every enclosing node.
func appendSchemaJSON(dst []byte, p SchemaProperty, root bool) []byte {
	dst = append(dst, `{"type":"`...)
	dst = append(dst, string(p.Type)...)
	dst = append(dst, '"')
	if !root {
		dst = appendSchemaDescription(dst, &p)
	}
	if p.Title != "" {
		dst = appendQuotedJSON(append(dst, `,"title":`...), p.Title)
	}
	if p.Default != nil {
		dst = append(append(dst, `,"default":`...), p.Default...)
	}
	if p.Path != "" {
		dst = appendQuotedJSON(append(dst, `,"path":`...), p.Path)
	}
	if p.Enum != nil {
		dst = appendSchemaStrings(append(dst, `,"enum":`...), p.Enum)
	}
	if p.Minimum != nil {
		dst = append(dst, `,"minimum":`...)
		dst = append(dst, string(*p.Minimum)...)
	}
	if p.Maximum != nil {
		dst = append(dst, `,"maximum":`...)
		dst = append(dst, string(*p.Maximum)...)
	}
	if p.MinLength != nil {
		dst = strconv.AppendUint(append(dst, `,"minLength":`...), *p.MinLength, 10)
	}
	if p.Properties != nil {
		dst = appendSchemaProperties(dst, p.Properties)
	}
	if p.Required != nil {
		dst = appendSchemaStrings(append(dst, `,"required":`...), p.Required)
	}
	if root {
		dst = appendSchemaDescription(dst, &p)
	}
	if p.AdditionalProperties != nil {
		dst = strconv.AppendBool(append(dst, `,"additionalProperties":`...), *p.AdditionalProperties)
	}
	if p.Items != nil {
		dst = appendSchemaJSON(append(dst, `,"items":`...), *p.Items, false)
	}
	return append(dst, '}')
}

func appendSchemaDescription(dst []byte, p *SchemaProperty) []byte {
	if !p.hasDescription() {
		return dst
	}
	return appendQuotedJSON(append(dst, `,"description":`...), p.Description)
}

func appendSchemaProperties(dst []byte, properties map[string]SchemaProperty) []byte {
	dst = append(dst, `,"properties":{`...)
	if len(properties) < 2 {
		for name, property := range properties {
			dst = appendSchemaJSON(append(appendQuotedJSON(dst, name), ':'), property, false)
		}
	} else {
		names := make([]string, 0, len(properties))
		for name := range properties {
			names = append(names, name)
		}
		slices.Sort(names)
		for i, name := range names {
			if i != 0 {
				dst = append(dst, ',')
			}
			dst = appendSchemaJSON(append(appendQuotedJSON(dst, name), ':'), properties[name], false)
		}
	}
	return append(dst, '}')
}

func appendSchemaStrings(dst []byte, list []string) []byte {
	dst = append(dst, '[')
	for i, text := range list {
		if i != 0 {
			dst = append(dst, ',')
		}
		dst = appendQuotedJSON(dst, text)
	}
	return append(dst, ']')
}
