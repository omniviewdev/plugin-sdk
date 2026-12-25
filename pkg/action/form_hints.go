package action

import (
	"bytes"
	"encoding/json"
	"errors"
	"math/big"
	"slices"
)

// formHints admits a property's Title and Default. A default is checked against the property's own
// assertions: a form that showed one the action would refuse would be wrong.
func (b *schemaBudget) formHints(p SchemaProperty, depth int) error {
	if p.Title != "" {
		if err := b.add(depth, 1, len(`,"title":`)); err != nil {
			return err
		}
		if err := b.quoted(depth, p.Title); err != nil {
			return err
		}
	}
	if p.Default == nil {
		return nil
	}
	if err := b.add(depth, 1, len(`,"default":`)+len(p.Default)); err != nil {
		return err
	}
	return checkSchemaDefault(p)
}

func checkSchemaDefault(p SchemaProperty) error {
	decoder := json.NewDecoder(bytes.NewReader(p.Default))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil || decoder.InputOffset() != int64(len(p.Default)) {
		return errors.New("schema default must be one JSON value")
	}
	switch typed := value.(type) {
	case bool:
		if p.Type == SchemaBoolean {
			return nil
		}
	case string:
		if p.Type == SchemaString && (p.Enum == nil || slices.Contains(p.Enum, typed)) {
			return nil
		}
	case json.Number:
		if p.Type == SchemaNumber || p.Type == SchemaInteger {
			return checkNumericDefault(p, typed)
		}
	}
	return errors.New("schema default does not fit its property")
}

func checkNumericDefault(p SchemaProperty, value json.Number) error {
	if err := checkSchemaNumber(string(value)); err != nil {
		return err
	}
	exact, ok := new(big.Rat).SetString(string(value))
	if !ok || (p.Type == SchemaInteger && !exact.IsInt()) {
		return errors.New("schema default does not fit its property")
	}
	if p.Minimum != nil {
		if minimum, ok := new(big.Rat).SetString(string(*p.Minimum)); ok && exact.Cmp(minimum) < 0 {
			return errors.New("schema default is below the minimum")
		}
	}
	if p.Maximum != nil {
		if maximum, ok := new(big.Rat).SetString(string(*p.Maximum)); ok && exact.Cmp(maximum) > 0 {
			return errors.New("schema default is above the maximum")
		}
	}
	return nil
}

// WithoutFormHints returns the descriptor without the members that only help a form: the Title and
// Default of its schemas' properties and FormState. It is what a host that does not announce them is
// sent, and what two declarations are compared by, since none of them changes what a run does. The
// descriptor itself is not changed, and one that states none is returned as it is.
func (d Descriptor) WithoutFormHints() Descriptor {
	d.FormState = ""
	d.ParamsSchema = schemaWithoutFormHints(d.ParamsSchema)
	d.OutputSchema = schemaWithoutFormHints(d.OutputSchema)
	d.ProgressSchema = schemaWithoutFormHints(d.ProgressSchema)
	return d
}

func schemaWithoutFormHints(s *Schema) *Schema {
	if s == nil || !anyFormHint(s.Properties) {
		return s
	}
	out := s.Clone()
	for name, property := range out.Properties {
		out.Properties[name] = propertyWithoutFormHints(property)
	}
	return &out
}

func anyFormHint(properties map[string]SchemaProperty) bool {
	for _, p := range properties {
		if p.Title != "" || p.Default != nil || anyFormHint(p.Properties) {
			return true
		}
		for items := p.Items; items != nil; items = items.Items {
			if items.Title != "" || items.Default != nil || anyFormHint(items.Properties) {
				return true
			}
		}
	}
	return false
}

// propertyWithoutFormHints changes a property of a schema that was cloned, so it shares nothing with
// the declaration it came from.
func propertyWithoutFormHints(p SchemaProperty) SchemaProperty {
	p.Title, p.Default = "", nil
	for name, child := range p.Properties {
		p.Properties[name] = propertyWithoutFormHints(child)
	}
	if p.Items != nil {
		items := propertyWithoutFormHints(*p.Items)
		p.Items = &items
	}
	return p
}
