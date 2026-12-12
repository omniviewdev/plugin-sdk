package resourcev2

import (
	"math"
	"testing"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

func TestRestrictedSchemaNumericBounds(t *testing.T) {
	zero, one := sdkaction.Number("0"), sdkaction.Number("1")
	for _, tc := range []struct {
		name  string
		typ   sdkaction.SchemaType
		value Value
		valid bool
	}{
		{"negative zero", sdkaction.SchemaNumber, Value{Kind: "double", Double: math.Copysign(0, -1)}, true},
		{"zero signed", sdkaction.SchemaInteger, Value{Kind: "int64", Int: "0"}, true},
		{"zero unsigned", sdkaction.SchemaInteger, Value{Kind: "uint64", Uint: "0"}, true},
		{"upper endpoint", sdkaction.SchemaNumber, Value{Kind: "double", Double: 1}, true},
		{"below", sdkaction.SchemaNumber, Value{Kind: "double", Double: -0.5}, false},
		{"above", sdkaction.SchemaNumber, Value{Kind: "uint64", Uint: "2"}, false},
		{"integer rejects fraction", sdkaction.SchemaInteger, Value{Kind: "double", Double: 0.5}, false},
		{"number accepts fraction", sdkaction.SchemaNumber, Value{Kind: "double", Double: 0.5}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := sdkaction.Schema{Properties: map[string]sdkaction.SchemaProperty{"n": {Type: tc.typ, Minimum: zero, Maximum: one}}}
			if err := ValidateSchemaValue(
				s,
				Value{Kind: "map", Map: map[string]Value{"n": tc.value}},
			); (err == nil) != tc.valid {
				t.Fatalf("valid=%v: %v", tc.valid, err)
			}
		})
	}
	// An array without an item schema does not constrain its elements.
	s := sdkaction.Schema{
		Properties: map[string]sdkaction.SchemaProperty{"items": {Type: sdkaction.SchemaArray}},
		Required:   []string{"items", "opaque"},
	}
	v := Value{
		Kind: "map",
		Map: map[string]Value{
			"items":  {Kind: "list", List: []Value{{Kind: "null"}, {Kind: "uint64", Uint: "18446744073709551615"}}},
			"opaque": {Kind: "bool", Bool: true},
		},
	}
	if err := ValidateSchemaValue(s, v); err != nil {
		t.Fatal(err)
	}
	delete(v.Map, "opaque")
	if err := ValidateSchemaValue(s, v); err == nil {
		t.Fatal("undeclared required member was not enforced")
	}
}
