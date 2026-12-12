package action

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
)

func TestSchemaByteBudgetAccountsForJSONEscapes(t *testing.T) {
	text := "\"\\\b\f\n\r\t\x00\x1f<>&\u2028\u2029é😀"
	quoted, err := json.Marshal(text)
	if err != nil {
		t.Fatal(err)
	}
	available := toolJSONLimits.bytes - len(`{"type":"object","description":""}`) - (len(quoted) - 2)
	schema := Schema{Description: text + strings.Repeat("<", available/6) + strings.Repeat("a", available%6)}
	encoded, err := json.Marshal(schema)
	if err != nil || len(encoded) != toolJSONLimits.bytes {
		t.Fatalf("want exact byte budget, got size=%d and %v", len(encoded), err)
	}
	var decoded Schema
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("encoded edge rejected: %v", err)
	}
	if decoded.Description != schema.Description {
		t.Fatal("schema annotation changed through JSON escaping")
	}
	schema.Description += "a"
	if err := ValidateSchema(schema); !errors.Is(err, ErrLimit) {
		t.Fatalf("schema whose escaping exceeds the byte budget admitted: %v", err)
	}
}

func TestSchemaDepthAndCycleBudget(t *testing.T) {
	const arrayDepth = toolJSONDepth - 4 // Root, properties map, child and child type.
	var schema Schema
	for _, depth := range []int{arrayDepth, arrayDepth + 1} {
		raw := `{"type":"object","properties":{"nested":` + strings.Repeat(`{"type":"array","items":`, depth) +
			`{"type":"boolean"}` + strings.Repeat("}", depth) + `}}`
		property := SchemaProperty{Type: SchemaBoolean}
		for range depth {
			property = SchemaProperty{Type: SchemaArray, Items: new(property)}
		}
		typed := Schema{Properties: map[string]SchemaProperty{"nested": property}}
		for _, err := range []error{json.Unmarshal([]byte(raw), &schema), ValidateSchema(typed)} {
			if depth == arrayDepth && err != nil {
				t.Fatalf("depth %d: unexpected error %v", depth, err)
			}
			if depth > arrayDepth && (!errors.Is(err, ErrLimit) || !strings.Contains(err.Error(), "depth")) {
				t.Fatalf("depth %d: want depth diagnostic, got %v", depth, err)
			}
		}
	}
	cycle := SchemaProperty{Type: SchemaArray}
	cycle.Items = &cycle
	if err := ValidateSchema(Schema{Properties: map[string]SchemaProperty{"cycle": cycle}}); !errors.Is(err, ErrLimit) {
		t.Fatalf("cyclic declaration not stopped by depth limit: %v", err)
	}
}

func TestSchemaExpansionCountsRawMembersAndSharedChildren(t *testing.T) {
	// Explicit empty annotations contribute a node. Four work units per
	// property and four for the root fit at this edge.
	for _, count := range []int{2499, 2500} {
		var raw strings.Builder
		raw.WriteString(`{"type":"object","properties":{`)
		for i := range count {
			if i != 0 {
				raw.WriteByte(',')
			}
			raw.WriteByte('"')
			raw.WriteString(strconv.Itoa(i))
			raw.WriteString(`":{"type":"boolean","description":""}`)
		}
		raw.WriteString(`}}`)
		data := []byte(raw.String())
		if err := ValidateJSON(data); err != nil {
			t.Fatalf("fixture should fit raw wire limits: %v", err)
		}
		var schema Schema
		if err := json.Unmarshal(data, &schema); (count == 2499 && err != nil) || (count == 2500 && !errors.Is(err, ErrLimit)) {
			t.Fatalf("%d properties: unexpected error %v", count, err)
		}
	}
	shared := SchemaProperty{Type: SchemaBoolean}
	for range 12 {
		item := SchemaProperty{Type: SchemaArray, Items: new(shared)}
		shared = SchemaProperty{Type: SchemaObject, Properties: map[string]SchemaProperty{"a": item, "b": item}}
	}
	if err := ValidateSchema(Schema{Properties: map[string]SchemaProperty{"shared": shared}}); !errors.Is(err, ErrLimit) {
		t.Fatalf("single pointer counted once despite repeated wire expansion: %v", err)
	}
}

func TestSchemaGoNumberBudgets(t *testing.T) {
	for _, text := range []string{
		"1" + strings.Repeat("0", maxExactNumberLength),
		"1e" + strconv.Itoa(maxExactExponent+1),
		"1e-" + strconv.Itoa(maxExactExponent+1),
	} {
		s := Schema{Properties: map[string]SchemaProperty{"n": {Type: SchemaNumber, Maximum: Number(text)}}}
		if err := ValidateSchema(s); !errors.Is(err, ErrLimit) {
			t.Fatalf("typed declaration numeric budget not enforced: %v", err)
		}
	}
}

func TestSchemaExplicitEmptyKeywordsRetainToolsWork(t *testing.T) {
	rootInstance := []byte(`{"opaque":` + schemaTestNullArray(499) + `}`)
	nestedInstance := []byte(`{"child":{"opaque":` + schemaTestNullArray(352) + `}}`)
	for _, tc := range []struct {
		name, absent, explicit string
		instance               []byte
	}{
		{"properties", `{"type":"object"}`, `{"type":"object","properties":{}}`, rootInstance},
		{"required", `{"type":"object"}`, `{"type":"object","required":[]}`, rootInstance},
		{"description", `{"type":"object"}`, `{"type":"object","description":""}`, rootInstance},
		{"nested collections", `{"type":"object","properties":{"child":{"type":"object"}}}`,
			`{"type":"object","properties":{"child":{"type":"object","properties":{},"required":[]}}}`, nestedInstance},
		{"nested description", `{"type":"object","properties":{"child":{"type":"object"}}}`,
			`{"type":"object","properties":{"child":{"type":"object","description":""}}}`, nestedInstance},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var schema Schema
			if err := json.Unmarshal([]byte(tc.absent), &schema); err != nil {
				t.Fatal(err)
			}
			if err := ValidateJSONValue(schema, tc.instance); err != nil {
				t.Fatalf("instance fits budget without empty fields: %v", err)
			}
			if err := json.Unmarshal([]byte(tc.explicit), &schema); err != nil {
				t.Fatal(err)
			}
			cloned := schema.Clone()
			encoded, err := json.Marshal(cloned)
			if err != nil {
				t.Fatal(err)
			}
			var wire Schema
			if err := json.Unmarshal(encoded, &wire); err != nil {
				t.Fatal(err)
			}
			for _, explicit := range []Schema{schema, cloned, wire} {
				if err := ValidateJSONValue(explicit, tc.instance); !errors.Is(err, ErrLimit) {
					t.Fatalf("explicit empty fields must count toward work through clone and wire, got %v", err)
				}
			}
		})
	}
}

func BenchmarkD4Validation(b *testing.B) {
	var schema Schema
	if err := json.Unmarshal([]byte(schemaTestNested), &schema); err != nil {
		b.Fatal(err)
	}
	validator, err := CompileSchema(schema)
	if err != nil {
		b.Fatal(err)
	}
	invalid := Schema{Properties: map[string]SchemaProperty{"n": {
		Type: SchemaInteger, Minimum: Number("9007199254740993"), Maximum: Number("9007199254740992"),
	}}}
	value := schemaTestNestedValue()
	raw := []byte(schemaTestNestedInput)
	largeInstance := []byte(`{"opaque":` + schemaTestNullArray(576) + `}`)
	largeToken := []byte(`{"opaque":1e` + strconv.Itoa(maxExactExponent+1) + `}`)
	for _, tc := range []struct {
		name   string
		check  func() error
		reject bool
	}{
		{"AdmitSchema", func() error { return ValidateSchema(schema) }, false},
		{"RejectInvertedExactBounds", func() error { return ValidateSchema(invalid) }, true},
		{"ValidateRawExact", func() error { return ValidateJSONValue(schema, raw) }, false},
		{"ValidateCompiledRawExact", func() error { return validator.ValidateJSON(raw) }, false},
		{"ValidateTaggedExact", func() error { return ValidateInstance(schema, value, schemaTestAccessor) }, false},
		{"ValidateCompiledTaggedExact", func() error { return ValidateCompiledInstance(validator, value, schemaTestAccessor) }, false},
		{"RejectInstanceWorkBudget", func() error { return ValidateJSONValue(Schema{}, largeInstance) }, true},
		{"RejectNumberBudget", func() error { return ValidateJSON(largeToken) }, true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if err := tc.check(); (err != nil) != tc.reject {
					b.Fatalf("unexpected validation result: %v", err)
				}
			}
		})
	}
}
