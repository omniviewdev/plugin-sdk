package action

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strconv"

	"github.com/omniviewdev/plugin-sdk/internal/credentialwire"
)

// formHints admits a property's Title and Default. A title is one bounded line that a person reads. A default is held
// to the property's own assertions: a form that showed one the action would refuse would be wrong.
func (b *schemaBudget) formHints(p SchemaProperty, depth int) error {
	if p.Title != "" {
		if len(p.Title) > credentialwire.MaxTitleBytes || !credentialwire.ValidPresentation(p.Title) {
			return errors.New("schema title must be one short line of plain text")
		}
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
	// As encoding/json writes it: compact and HTML-escaped, which is up to six times a character's size.
	encoded, err := json.Marshal(p.Default)
	if err != nil {
		return errors.New("schema default must be one JSON value")
	}
	if err = b.add(depth, 1, len(`,"default":`)+len(encoded)); err != nil {
		return err
	}
	_, err = p.DefaultScalar()
	return err
}

// defaultMember is the name of a property's stated default.
const defaultMember = "default"

// DefaultScalar is the stated Default as the value a run is given: of the property's type, within its enum, bounds and
// minLength. An integer is int64, or uint64 above its range, and a number is a double. It is an error when there is
// none.
func (p SchemaProperty) DefaultScalar() (Scalar, error) {
	bare := p
	bare.Title, bare.Default = "", nil
	switch p.Type {
	case SchemaBoolean, SchemaString, SchemaInteger, SchemaNumber:
	case SchemaObject, SchemaArray:
		return Scalar{}, errors.New("only a string, number, integer or boolean property has a schema default")
	default:
		return Scalar{}, errors.New("only a string, number, integer or boolean property has a schema default")
	}
	if !json.Valid(p.Default) {
		return Scalar{}, errors.New("schema default must be one JSON value")
	}
	one := Schema{Properties: map[string]SchemaProperty{defaultMember: bare}, Required: []string{defaultMember}}
	wrapped := slices.Concat([]byte(`{"`+defaultMember+`":`), p.Default, []byte(`}`))
	if err := ValidateJSONValue(one, wrapped); err != nil {
		return Scalar{}, fmt.Errorf("schema default does not fit its property: %w", err)
	}
	var out Scalar
	switch p.Type {
	case SchemaBoolean:
		out.Kind = scalarBool
		return out, json.Unmarshal(p.Default, &out.Bool)
	case SchemaString:
		out.Kind = scalarString
		return out, json.Unmarshal(p.Default, &out.String)
	case SchemaInteger:
		exact, ok := new(big.Rat).SetString(string(p.Default))
		switch {
		case ok && exact.IsInt() && exact.Num().IsInt64():
			out.Kind, out.Int = scalarInt, exact.Num().String()
		case ok && exact.IsInt() && exact.Num().IsUint64():
			out.Kind, out.Uint = scalarUint, exact.Num().String()
		default:
			return Scalar{}, errors.New("schema default is outside the 64-bit integers")
		}
		return out, nil
	case SchemaNumber, SchemaObject, SchemaArray: // the latter two were refused above
		fallthrough
	default:
		number, err := strconv.ParseFloat(string(p.Default), 64)
		if err != nil {
			return Scalar{}, errors.New("schema default is outside the doubles")
		}
		if !p.boundsHold(number) {
			return Scalar{}, errors.New("schema default is a double outside its property's bounds")
		}
		out.Kind, out.Double = scalarDouble, number
		return out, nil
	}
}

// boundsHold reports whether the double is within the property's bounds, compared exactly as a run's input is.
// Rounding a written number to a double can move it across one.
func (p SchemaProperty) boundsHold(number float64) bool {
	exact := new(big.Rat).SetFloat64(number)
	// beyond is what Cmp says of a number on the far side of the bound.
	within := func(bound *json.Number, beyond int) bool {
		if bound == nil {
			return true
		}
		limit, ok := new(big.Rat).SetString(bound.String())
		return ok && exact.Cmp(limit) != beyond
	}
	return within(p.Minimum, -1) && within(p.Maximum, 1)
}

// HasFormHints reports whether any property states a Title or a Default. Only an action's descriptor takes them: it is
// the one declaration that is sent without them to a host that does not read them.
func (s Schema) HasFormHints() bool { return anyFormHint(s.Properties) }

// HasFormHints reports whether the property, or one within it, states a Title or a Default.
func (p SchemaProperty) HasFormHints() bool {
	return anyFormHint(map[string]SchemaProperty{"": p})
}

// WithoutFormHints returns the descriptor without the Title and Default of its schemas' properties and
// without FormState: what a host that does not announce them is sent, and therefore what such a host
// pins a run to. A pin matches the declaration in full or this form of it. It is not the declaration
// with the same effect: a Default is what a run is given. The descriptor itself is not changed, and one
// that states none of them is returned as it is.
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
