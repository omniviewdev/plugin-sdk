package resourcev2

import (
	"reflect"
	"strings"
	"testing"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

func TestRestrictedSchemaExactNumericKinds(t *testing.T) {
	const (
		signedLimit = "9223372036854775808"
		exactBound  = "9007199254740993"
	)
	for _, tc := range []struct {
		name    string
		minimum string
		value   Value
		valid   bool
	}{
		{"largest signed integer", signedLimit, Value{Kind: "int64", Int: "9223372036854775807"}, false},
		{"unsigned lower endpoint", signedLimit, Value{Kind: "uint64", Uint: signedLimit}, true},
		{"largest unsigned integer", signedLimit, Value{Kind: "uint64", Uint: "18446744073709551615"}, true},
		{"integral double", signedLimit, Value{Kind: "double", Double: 1 << 63}, true},
		{"no string coercion", signedLimit, Value{Kind: "string", String: signedLimit}, false},
		{"signed value below exact bound", exactBound, Value{Kind: "int64", Int: "9007199254740992"}, false},
		{"signed value at exact bound", exactBound, Value{Kind: "int64", Int: exactBound}, true},
		{"unsigned value at exact bound", exactBound, Value{Kind: "uint64", Uint: exactBound}, true},
		{"double below exact bound", exactBound, Value{Kind: "double", Double: 9007199254740992}, false},
		{"double above exact bound", exactBound, Value{Kind: "double", Double: 9007199254740994}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			schema := sdkaction.Schema{
				Properties: map[string]sdkaction.SchemaProperty{
					"n": {Type: sdkaction.SchemaInteger, Minimum: sdkaction.Number(tc.minimum)},
				},
				Required: []string{"n"},
			}
			input := Value{Kind: "map", Map: map[string]Value{"n": tc.value}}
			err := ValidateSchemaValue(schema, input)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v: %v", tc.valid, err)
			}
			if !reflect.DeepEqual(input.Map["n"], tc.value) {
				t.Fatal("numeric value changed")
			}
		})
	}
}

func TestRestrictedSchemaNestedRequiredAndEnum(t *testing.T) {
	s := sdkaction.Schema{
		Properties: map[string]sdkaction.SchemaProperty{
			"o": {
				Type:       sdkaction.SchemaObject,
				Properties: map[string]sdkaction.SchemaProperty{"s": {Type: sdkaction.SchemaString, Enum: []string{"yes"}}},
				Required:   []string{"s"},
			},
		},
		Required: []string{"o"},
	}
	for _, tc := range []struct {
		value Value
		valid bool
	}{
		{Value{Kind: "map", Map: map[string]Value{"o": {Kind: "map", Map: map[string]Value{"s": {Kind: "string", String: "yes"}, "extra": {Kind: "bool", Bool: true}}}}}, true},
		{Value{Kind: "map", Map: map[string]Value{"o": {Kind: "map"}}}, false},
		{Value{Kind: "map", Map: map[string]Value{"o": {Kind: "map", Map: map[string]Value{"s": {Kind: "string", String: "no"}}}}}, false},
		{Value{Kind: "map"}, false},
	} {
		if err := ValidateSchemaValue(s, tc.value); (err == nil) != tc.valid {
			t.Fatalf("valid=%v: %v", tc.valid, err)
		}
	}
}

func TestActionDescriptorSchemaScopeAndLane(t *testing.T) {
	request := typeActionRequest()
	request.Input = Value{Kind: "map"}
	descriptor := sdkaction.Descriptor{
		ID:           request.Action,
		Scope:        sdkaction.ScopeType,
		Effect:       sdkaction.EffectRead,
		ParamsSchema: (&sdkaction.Schema{}).Ptr(),
		OutputSchema: (&sdkaction.Schema{}).Ptr(),
	}
	if err := ValidateActionDescriptorRequest(request, descriptor, false); err != nil {
		t.Fatal(err)
	}
	if err := ValidateActionDescriptorRequest(request, descriptor, true); err == nil {
		t.Fatal("wrong lane admitted")
	}
	descriptor.Scope = sdkaction.ScopeInstance
	if err := ValidateActionDescriptorRequest(request, descriptor, false); err == nil {
		t.Fatal("wrong scope admitted")
	}
	if err := ValidateActionOutput(descriptor, Value{Kind: "string", String: "not object"}); err == nil {
		t.Fatal("invalid output admitted")
	}
}

func TestTaggedSchemaValidatesClosedObjectsAndArrayItems(t *testing.T) {
	closed := false
	minLength := uint64(2)
	schema := sdkaction.Schema{
		AdditionalProperties: &closed,
		Properties: map[string]sdkaction.SchemaProperty{
			"filters": {
				Type: sdkaction.SchemaArray,
				Items: &sdkaction.SchemaProperty{
					Type: sdkaction.SchemaObject, AdditionalProperties: &closed, Required: []string{"name"},
					Properties: map[string]sdkaction.SchemaProperty{"name": {Type: sdkaction.SchemaString, MinLength: &minLength}},
				},
			},
		},
		Required: []string{"filters"},
	}
	const opaqueValue = "opaque-sensitive-payload"
	for _, tc := range []struct {
		name   string
		mutate func(Value)
	}{
		{"valid", nil},
		{"extra root property", func(v Value) { v.Map["extra"] = Value{Kind: "string", String: opaqueValue} }},
		{"extra item property", func(v Value) {
			v.Map["filters"].List[0].Map["extra"] = Value{Kind: "string", String: opaqueValue}
		}},
		{"items must be objects", func(v Value) { v.Map["filters"].List[0] = Value{Kind: "string", String: opaqueValue} }},
		{"missing item property", func(v Value) { delete(v.Map["filters"].List[0].Map, "name") }},
		{"character length", func(v Value) { v.Map["filters"].List[0].Map["name"] = Value{Kind: "string", String: "é"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := Value{Kind: "map", Map: map[string]Value{
				"filters": {Kind: "list", List: []Value{
					{Kind: "map", Map: map[string]Value{"name": {Kind: "string", String: "é界"}}},
				}},
			}}
			if tc.mutate == nil {
				if err := ValidateSchemaValue(schema, input); err != nil {
					t.Fatal(err)
				}
				return
			}
			tc.mutate(input)
			err := ValidateSchemaValue(schema, input)
			if ErrorCode(err) != "INVALID_REQUEST" || strings.Contains(err.Error(), opaqueValue) {
				t.Fatalf("want sanitized INVALID_REQUEST, got %v", err)
			}
		})
	}
}
