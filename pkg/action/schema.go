package action

import (
	"encoding/json"
	"slices"
)

// SchemaType names a primitive in the action schema subset of Draft 2020-12.
type SchemaType string

const (
	SchemaString  SchemaType = "string"
	SchemaInteger SchemaType = "integer"
	SchemaNumber  SchemaType = "number"
	SchemaBoolean SchemaType = "boolean"
	SchemaObject  SchemaType = "object"
	SchemaArray   SchemaType = "array"
)

// SchemaProperty is one type and its supported assertions. Absent Items leaves
// array elements unconstrained. Absent AdditionalProperties leaves objects open.
// Nil bounds and counts are absent; pointers to zero set an actual constraint.
type SchemaProperty struct {
	Type                 SchemaType                `json:"type"`
	Description          string                    `json:"description,omitempty"`
	Enum                 []string                  `json:"enum,omitempty"`
	Minimum              *json.Number              `json:"minimum,omitempty"`
	Maximum              *json.Number              `json:"maximum,omitempty"`
	MinLength            *uint64                   `json:"minLength,omitempty"`
	Properties           map[string]SchemaProperty `json:"properties,omitzero"`
	Required             []string                  `json:"required,omitzero"`
	AdditionalProperties *bool                     `json:"additionalProperties,omitempty"`
	Items                *SchemaProperty           `json:"items,omitempty"`
	// Title is what a person reads in place of the property's key, which stays the name on the wire: one line of
	// plain text of at most 64 bytes. Empty: none is stated.
	Title string `budget:"free-when-absent" json:"title,omitempty"`
	// Default is the value the action uses when the property is not sent, as its JSON text: false, 30 or
	// "fast". Nil: none is stated, which is not false, zero or empty. The SDK's controller puts it in the input of
	// a property that is absent before it calls the handler, so it is what a run does; a host shows it and never
	// sends it. Only a string, number, integer or boolean property of an object that does not require it has one,
	// of its own type and within its enum, bounds and minLength.
	Default json.RawMessage `budget:"free-when-absent" json:"default,omitempty"`
	// Path is where in a chosen object the value that this parameter sets stands now: a JSON Pointer (RFC 6901) below
	// the root of its body, through maps and by index through lists. A host shows what stands there in the parameter's
	// field, from its own reading of the object, and runs no code of the plugin for it. Only a string, number, integer
	// or boolean parameter of an action that accepts chosen objects has one, and it has no Default and is not Required.
	// Empty: none is shown.
	Path string `budget:"free-when-absent" json:"path,omitempty"`

	explicitEmptyDescription bool
}

func (p *SchemaProperty) hasDescription() bool {
	return p.Description != "" || p.explicitEmptyDescription
}

// Schema is an object-root declaration. A zero Schema is an open object schema,
// not an absent declaration. A closed object with no properties accepts only {}.
// Explicit empty fields count toward the tools work budget.
type Schema struct {
	Properties           map[string]SchemaProperty `json:"properties,omitzero"`
	Required             []string                  `json:"required,omitzero"`
	Description          string                    `json:"description,omitempty"`
	AdditionalProperties *bool                     `json:"additionalProperties,omitempty"`

	// A string's zero value remains absent for Go declarations. A decoded
	// empty annotation retains presence because it costs a tools work node.
	explicitEmptyDescription bool
}

// Ptr returns a shallow pointer copy of the declaration.
func (s Schema) Ptr() *Schema { return &s }

// Number builds a present numeric bound from its exact JSON lexeme. Schema
// admission rejects malformed and out-of-budget lexemes.
func Number(text string) *json.Number { return new(json.Number(text)) }

// Clone returns an independent copy of an admitted declaration.
func (s Schema) Clone() Schema {
	s.Properties = cloneSchemaProperties(s.Properties)
	s.Required = slices.Clone(s.Required)
	s.AdditionalProperties = cloneSchemaPointer(s.AdditionalProperties)
	return s
}

func cloneSchemaProperties(properties map[string]SchemaProperty) map[string]SchemaProperty {
	if properties == nil {
		return nil
	}
	cloned := make(map[string]SchemaProperty, len(properties))
	for name, property := range properties {
		cloned[name] = cloneSchemaProperty(property)
	}
	return cloned
}

func cloneSchemaProperty(p SchemaProperty) SchemaProperty {
	p.Properties = cloneSchemaProperties(p.Properties)
	p.Required = slices.Clone(p.Required)
	p.Enum = slices.Clone(p.Enum)
	p.Default = slices.Clone(p.Default)
	p.AdditionalProperties = cloneSchemaPointer(p.AdditionalProperties)
	p.MinLength = cloneSchemaPointer(p.MinLength)
	p.Minimum = cloneSchemaPointer(p.Minimum)
	p.Maximum = cloneSchemaPointer(p.Maximum)
	if p.Items != nil {
		items := cloneSchemaProperty(*p.Items)
		p.Items = &items
	}
	return p
}

func cloneSchemaPointer[T any](p *T) *T {
	if p == nil {
		return nil
	}
	return new(*p)
}

func (s Schema) root() SchemaProperty {
	return SchemaProperty{
		Type:                     SchemaObject,
		Properties:               s.Properties,
		Required:                 s.Required,
		Description:              s.Description,
		AdditionalProperties:     s.AdditionalProperties,
		explicitEmptyDescription: s.explicitEmptyDescription,
	}
}
