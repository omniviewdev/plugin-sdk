package action

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
)

func TestSchemaRejectsInvalidWireDeclarations(t *testing.T) {
	for name, raw := range map[string]string{
		"null root":             `null`,
		"implicit root":         `{}`,
		"nonobject root":        `{"type":"array"}`,
		"missing child type":    `{"type":"object","properties":{"sensitive":{"minimum":0}}}`,
		"type duplicate":        `{"type":"object","type":"object"}`,
		"type case":             `{"Type":"object"}`,
		"type union":            `{"type":["object","null"]}`,
		"duplicate property":    `{"type":"object","properties":{"sensitive":{"type":"string"},"sensitive":{"type":"boolean"}}}`,
		"duplicate required":    `{"type":"object","required":["sensitive","sensitive"]}`,
		"empty property name":   `{"type":"object","properties":{"":{"type":"string"}}}`,
		"empty required name":   `{"type":"object","properties":{"nested":{"type":"object","required":[""]}}}`,
		"null required":         `{"type":"object","required":null}`,
		"null properties":       `{"type":"object","properties":null}`,
		"null description":      `{"type":"object","description":null}`,
		"additional schema":     `{"type":"object","additionalProperties":{"type":"string"}}`,
		"additional null":       `{"type":"object","additionalProperties":null}`,
		"additional wrong type": `{"type":"object","properties":{"sensitive":{"type":"array","additionalProperties":false}}}`,
		"boolean item schema":   `{"type":"object","properties":{"sensitive":{"type":"array","items":true}}}`,
		"tuple items":           `{"type":"object","properties":{"sensitive":{"type":"array","items":[{"type":"string"}]}}}`,
		"items wrong type":      `{"type":"object","properties":{"sensitive":{"type":"string","items":{"type":"number"}}}}`,
		"items ref":             `{"type":"object","properties":{"sensitive":{"type":"array","items":{"type":"string","$ref":"#"}}}}`,
		"remote ref":            `{"type":"object","$ref":"https://example.invalid/sensitive"}`,
		"defs":                  `{"type":"object","$defs":{"sensitive":{"type":"string"}}}`,
		"schema dialect":        `{"type":"object","$schema":"https://json-schema.org/draft/2020-12/schema"}`,
		"composition":           `{"type":"object","allOf":[{"type":"object"}]}`,
		"default presence":      `{"type":"object","properties":{"sensitive":{"type":"string","default":null}}}`,
		"format":                `{"type":"object","properties":{"sensitive":{"type":"string","format":"email"}}}`,
		"keyword case":          `{"type":"object","properties":{"sensitive":{"type":"string","MinLength":1}}}`,
		"count on array":        `{"type":"object","properties":{"sensitive":{"type":"array","minLength":0}}}`,
		"empty enum":            `{"type":"object","properties":{"sensitive":{"type":"string","enum":[]}}}`,
		"duplicate enum":        `{"type":"object","properties":{"sensitive":{"type":"string","enum":["a","\u0061"]}}}`,
		"nonstring enum":        `{"type":"object","properties":{"sensitive":{"type":"string","enum":[1]}}}`,
		"enum on number":        `{"type":"object","properties":{"sensitive":{"type":"number","enum":["1"]}}}`,
		"bounds on bool":        `{"type":"object","properties":{"sensitive":{"type":"boolean","minimum":0}}}`,
		"properties on string":  `{"type":"object","properties":{"sensitive":{"type":"string","properties":{}}}}`,
		"string bound":          `{"type":"object","properties":{"sensitive":{"type":"number","maximum":"0.1"}}}`,
		"null bound":            `{"type":"object","properties":{"sensitive":{"type":"integer","minimum":null}}}`,
		"inverted exact bounds": `{"type":"object","properties":{"sensitive":{"type":"integer","minimum":9007199254740993,"maximum":9007199254740992}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			schema := Schema{Description: "keep"}
			err := json.Unmarshal([]byte(raw), &schema)
			if err == nil || strings.Contains(err.Error(), "sensitive") || schema.Description != "keep" {
				t.Fatalf("wanted redacted rejection without replacing prior schema, got %v", err)
			}
		})
	}
	property := SchemaProperty{Type: SchemaBoolean}
	if err := json.Unmarshal([]byte(`{"type":"array","items":null}`), &property); err == nil || property.Type != SchemaBoolean {
		t.Fatalf("standalone node must reject null items without replacing receiver: %v", err)
	}
}

func TestSchemaRejectsInvalidGoDeclarations(t *testing.T) {
	for name, schema := range map[string]Schema{
		"duplicate required":  {Required: []string{"reason", "reason"}},
		"empty property name": {Properties: map[string]SchemaProperty{"": {Type: SchemaString}}},
		"empty required name": {Required: []string{""}},
		"invalid UTF-8":       {Description: "\xff"},
		"malformed child":     {Properties: map[string]SchemaProperty{"n": {Type: SchemaNumber, Minimum: Number("1/3")}}},
		"nonfinite bound":     {Properties: map[string]SchemaProperty{"n": {Type: SchemaNumber, Maximum: Number("+Inf")}}},
		"leading zeros":       {Properties: map[string]SchemaProperty{"n": {Type: SchemaNumber, Maximum: Number("0123")}}},
		"duplicate enum":      {Properties: map[string]SchemaProperty{"n": {Type: SchemaString, Enum: []string{"a", "a"}}}},
		"empty enum":          {Properties: map[string]SchemaProperty{"n": {Type: SchemaString, Enum: []string{}}}},
		"wrong type count":    {Properties: map[string]SchemaProperty{"n": {Type: SchemaBoolean, MinLength: new(uint64(0))}}},
	} {
		t.Run(name, func(t *testing.T) {
			if err := ValidateSchema(schema); err == nil {
				t.Fatal("invalid declaration admitted")
			}
			if _, err := json.Marshal(schema); err == nil {
				t.Fatal("invalid declaration serialized")
			}
		})
	}
}

func TestSchemaPreservesExactBoundLexemes(t *testing.T) {
	for _, lexeme := range []string{
		"9007199254740993", "-9007199254740993", "18446744073709551615", "0.1",
		"0.1000000000000000055511151231257827021181583404541015625", "5E-1", "1e-400", "-0",
	} {
		t.Run(lexeme, func(t *testing.T) {
			original := Schema{Properties: map[string]SchemaProperty{"n": {
				Type: SchemaNumber, Minimum: Number(lexeme), Maximum: Number(lexeme),
			}}}
			encoded, err := json.Marshal(original)
			if err != nil {
				t.Fatal(err)
			}
			var decoded Schema
			if err := json.Unmarshal(encoded, &decoded); err != nil {
				t.Fatal(err)
			}
			property := decoded.Properties["n"]
			if property.Minimum == nil || property.Maximum == nil ||
				string(*property.Minimum) != lexeme || string(*property.Maximum) != lexeme {
				t.Fatalf("bound changed on wire: %s", encoded)
			}
		})
	}
}

func TestSchemaMinLengthCountBudget(t *testing.T) {
	decode := func(count string) (SchemaProperty, error) {
		var p SchemaProperty
		err := json.Unmarshal([]byte(`{"type":"string","minLength":`+count+`}`), &p)
		return p, err
	}
	for _, tc := range []struct {
		text string
		want uint64
	}{
		{"1.0e1", 10}, {"-0", 0}, {strconv.FormatUint(maxSchemaCount, 10), maxSchemaCount},
	} {
		p, err := decode(tc.text)
		if err != nil || p.MinLength == nil || *p.MinLength != tc.want {
			t.Fatalf("%s: wanted present count %d, got %v", tc.text, tc.want, err)
		}
	}
	for _, number := range []string{"-1", "0.5", "\"1\"", "null"} {
		if _, err := decode(number); err == nil || errors.Is(err, ErrLimit) {
			t.Fatalf("%s: invalid count not rejected: %v", number, err)
		}
	}
	for _, number := range []string{strconv.FormatUint(maxSchemaCount+1, 10), "18446744073709551616", "1e100"} {
		if _, err := decode(number); !errors.Is(err, ErrLimit) {
			t.Fatalf("%s: wanted count limit, got %v", number, err)
		}
	}
	p := SchemaProperty{Type: SchemaString, MinLength: new(maxSchemaCount + 1)}
	if err := ValidateSchema(Schema{Properties: map[string]SchemaProperty{"s": p}}); !errors.Is(err, ErrLimit) {
		t.Fatalf("Go count exceeds limit: %v", err)
	}
}

func TestSchemaCloneSeparatesNestedAssertions(t *testing.T) {
	var original Schema
	raw := `{"type":"object","additionalProperties":false,"description":"root","required":["items"],"properties":{"items":{"type":"array","items":{"type":"object","additionalProperties":true,"required":["name","n"],"properties":{"name":{"type":"string","enum":["one","two"],"minLength":1},"n":{"type":"number","minimum":0,"maximum":9007199254740993}}}}}}`
	if err := json.Unmarshal([]byte(raw), &original); err != nil {
		t.Fatal(err)
	}
	before, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	cloned := original.Clone()
	*cloned.AdditionalProperties = true
	cloned.Required[0] = "other"
	items := cloned.Properties["items"].Items
	*items.AdditionalProperties = false
	items.Required[0] = "changed"
	name := items.Properties["name"]
	name.Enum[0] = "changed"
	*name.MinLength = 4
	n := items.Properties["n"]
	*n.Minimum = "1"
	*n.Maximum = "2"
	delete(items.Properties, "n")
	delete(cloned.Properties, "items")
	after, err := json.Marshal(original)
	if err != nil || string(after) != string(before) {
		t.Fatalf("mutating clone changed original: %s; %v", after, err)
	}
}
