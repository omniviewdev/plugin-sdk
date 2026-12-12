package action

import (
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"testing"
)

const schemaTestNested = `{
  "type":"object",
  "description":"Constrained records",
  "required":["items"],
  "additionalProperties":false,
  "properties":{
    "items":{"type":"array","items":{
      "type":"object","required":["name","n","enabled"],"additionalProperties":false,
      "properties":{
        "name":{"type":"string","enum":["a😀","😀",""],"minLength":2},
        "n":{"type":"integer","minimum":9007199254740993,"maximum":9007199254740993},
        "enabled":{"type":"boolean"}
      }
    }}
  }
}`

const schemaTestNestedInput = `{"items":[{"name":"a😀","n":9007199254740993,"enabled":true}]}`

type schemaTestTagged struct {
	kind   string
	object map[string]schemaTestTagged
	list   []schemaTestTagged
	text   string
	double float64
}

var schemaTestAccessor = Accessor[schemaTestTagged]{
	Kind:   func(v schemaTestTagged) string { return v.kind },
	Object: func(v schemaTestTagged) map[string]schemaTestTagged { return v.object },
	List:   func(v schemaTestTagged) []schemaTestTagged { return v.list },
	String: func(v schemaTestTagged) string { return v.text },
	Double: func(v schemaTestTagged) float64 { return v.double },
}

func schemaTestObject(fields map[string]schemaTestTagged) schemaTestTagged {
	return schemaTestTagged{kind: "map", object: fields}
}

func schemaTestNestedValue() schemaTestTagged {
	return schemaTestObject(map[string]schemaTestTagged{"items": {
		kind: "list",
		list: []schemaTestTagged{schemaTestObject(map[string]schemaTestTagged{
			"name":    {kind: "string", text: "a😀"},
			"n":       {kind: "uint64", text: "9007199254740993"},
			"enabled": {kind: "bool"},
		})},
	}})
}

func TestSchemaTaggedAndRawNestedParity(t *testing.T) {
	var schema Schema
	if err := json.Unmarshal([]byte(schemaTestNested), &schema); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, raw string
		mutate    func(map[string]schemaTestTagged)
	}{
		{"valid", schemaTestNestedInput, nil},
		{"unexpected member", `{"items":[{"name":"a😀","n":9007199254740993,"enabled":true,"extra":null}]}`,
			func(item map[string]schemaTestTagged) { item["extra"] = schemaTestTagged{kind: "null"} }},
		{"missing member", `{"items":[{"name":"a😀","n":9007199254740993}]}`,
			func(item map[string]schemaTestTagged) { delete(item, "enabled") }},
		{"wrong type", `{"items":[{"name":"a😀","n":9007199254740993,"enabled":"true"}]}`,
			func(item map[string]schemaTestTagged) {
				item["enabled"] = schemaTestTagged{kind: "string", text: "true"}
			}},
		{"outside enum", `{"items":[{"name":"ab","n":9007199254740993,"enabled":true}]}`,
			func(item map[string]schemaTestTagged) { item["name"] = schemaTestTagged{kind: "string", text: "ab"} }},
		{"one code point", `{"items":[{"name":"😀","n":9007199254740993,"enabled":true}]}`,
			func(item map[string]schemaTestTagged) { item["name"] = schemaTestTagged{kind: "string", text: "😀"} }},
		{"outside exact minimum", `{"items":[{"name":"a😀","n":9007199254740992,"enabled":true}]}`,
			func(item map[string]schemaTestTagged) {
				item["n"] = schemaTestTagged{kind: "uint64", text: "9007199254740992"}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value := schemaTestNestedValue()
			if tc.mutate != nil {
				tc.mutate(value.object["items"].list[0].object)
			}
			rawErr := ValidateJSONValue(schema, []byte(tc.raw))
			taggedErr := ValidateInstance(schema, value, schemaTestAccessor)
			if want := tc.mutate == nil; (rawErr == nil) != want || (taggedErr == nil) != want {
				t.Fatalf("valid=%v, raw=%v, tagged=%v", want, rawErr, taggedErr)
			}
		})
	}
}

func TestSchemaObjectPresenceAndOpenItems(t *testing.T) {
	closed := Schema{AdditionalProperties: new(false)}
	if err := ValidateJSONValue(closed, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err := ValidateJSONValue(closed, []byte(`{"argument":null}`)); err == nil {
		t.Fatal("closed no-argument schema admitted an argument")
	}
	if err := ValidateJSONValue(Schema{}, []byte(`null`)); err == nil {
		t.Fatal("null is not an object")
	}

	open := Schema{
		Properties: map[string]SchemaProperty{"items": {Type: SchemaArray}},
		Required:   []string{"opaque"},
	}
	const timestamp = "2026-12-12T18:17:16Z"
	instance := schemaTestObject(map[string]schemaTestTagged{
		"items": {kind: "list", list: []schemaTestTagged{
			{kind: "timestamp", text: timestamp}, {kind: "null"},
		}},
		"opaque": {kind: "null"},
	})
	if err := ValidateInstance(open, instance, schemaTestAccessor); err != nil {
		t.Fatal(err)
	}
	if err := ValidateJSONValue(open, []byte(`{"items":["`+timestamp+`",null],"opaque":null}`)); err != nil {
		t.Fatal(err)
	}
	delete(instance.object, "opaque")
	if err := ValidateInstance(open, instance, schemaTestAccessor); err == nil {
		t.Fatal("undeclared required member not enforced on tagged value")
	}
	if err := ValidateJSONValue(open, []byte(`{"items":[]}`)); err == nil {
		t.Fatal("undeclared required member not enforced on raw JSON")
	}

	textual := Schema{Properties: map[string]SchemaProperty{"when": {Type: SchemaString}}}
	value := schemaTestObject(map[string]schemaTestTagged{"when": {kind: "timestamp", text: timestamp}})
	if err := ValidateInstance(textual, value, schemaTestAccessor); err == nil {
		t.Fatal("timestamp tag coerced to string")
	}
}

func TestSchemaExactNumericParity(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		property  SchemaProperty
		value     schemaTestTagged
		valid     bool
	}{
		{"uint64 endpoint", "18446744073709551615", SchemaProperty{Type: SchemaInteger, Minimum: Number("18446744073709551615")}, schemaTestTagged{kind: "uint64", text: "18446744073709551615"}, true},
		{"below uint64 endpoint", "18446744073709551614", SchemaProperty{Type: SchemaInteger, Minimum: Number("18446744073709551615")}, schemaTestTagged{kind: "uint64", text: "18446744073709551614"}, false},
		{"exact signed exponent", "-9.007199254740993e15", SchemaProperty{Type: SchemaInteger, Maximum: Number("-9007199254740993")}, schemaTestTagged{kind: "int64", text: "-9007199254740993"}, true},
		{"above negative maximum", "-9007199254740992", SchemaProperty{Type: SchemaNumber, Maximum: Number("-9007199254740993")}, schemaTestTagged{kind: "int64", text: "-9007199254740992"}, false},
		{"integral double", "1.0e1", SchemaProperty{Type: SchemaInteger}, schemaTestTagged{kind: "double", double: 10}, true},
		{"fractional double", "5e-1", SchemaProperty{Type: SchemaInteger}, schemaTestTagged{kind: "double", double: 0.5}, false},
		{"inclusive fraction", "5e-1", SchemaProperty{Type: SchemaNumber, Minimum: Number("0.50"), Maximum: Number("0.5")}, schemaTestTagged{kind: "double", double: 0.5}, true},
		{"negative zero", "-0", SchemaProperty{Type: SchemaInteger, Minimum: Number("0"), Maximum: Number("-0")}, schemaTestTagged{kind: "double", double: math.Copysign(0, -1)}, true},
		{"numeric string", `"10"`, SchemaProperty{Type: SchemaInteger}, schemaTestTagged{kind: "string", text: "10"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			schema := Schema{Properties: map[string]SchemaProperty{"n": tc.property}}
			value := schemaTestObject(map[string]schemaTestTagged{"n": tc.value})
			rawErr := ValidateJSONValue(schema, []byte(`{"n":`+tc.raw+`}`))
			taggedErr := ValidateInstance(schema, value, schemaTestAccessor)
			if (rawErr == nil) != tc.valid || (taggedErr == nil) != tc.valid {
				t.Fatalf("valid=%v, raw=%v, tagged=%v", tc.valid, rawErr, taggedErr)
			}
		})
	}
}

func TestSchemaDoubleUsesBinaryValueAndRawUsesDecimal(t *testing.T) {
	const exactFloat = "0.1000000000000000055511151231257827021181583404541015625"
	value := schemaTestObject(map[string]schemaTestTagged{"n": {kind: "double", double: 0.1}})
	decimal := Schema{Properties: map[string]SchemaProperty{"n": {Type: SchemaNumber, Maximum: Number("0.1")}}}
	if err := ValidateJSONValue(decimal, []byte(`{"n":0.1}`)); err != nil {
		t.Fatal(err)
	}
	if err := ValidateJSONValue(decimal, []byte(`{"n":`+exactFloat+`}`)); err == nil {
		t.Fatal("exact decimal above the maximum was rounded down")
	}
	if err := ValidateInstance(decimal, value, schemaTestAccessor); err == nil {
		t.Fatal("binary value above the decimal maximum was rounded down")
	}
	binary := Schema{Properties: map[string]SchemaProperty{"n": {
		Type: SchemaNumber, Minimum: Number(exactFloat), Maximum: Number(exactFloat),
	}}}
	if err := ValidateInstance(binary, value, schemaTestAccessor); err != nil {
		t.Fatal(err)
	}
	value.object["n"] = schemaTestTagged{kind: "double", double: math.Nextafter(0.1, 0)}
	if err := ValidateInstance(binary, value, schemaTestAccessor); err == nil {
		t.Fatal("previous binary value rounded to the minimum")
	}
}

func TestSchemaRawNumbersOutsideNativeRange(t *testing.T) {
	for _, tc := range []struct {
		property SchemaProperty
		number   string
		valid    bool
	}{
		{SchemaProperty{Type: SchemaInteger}, "1e4096", true},
		{SchemaProperty{Type: SchemaInteger}, "1e-4096", false},
		{SchemaProperty{Type: SchemaInteger}, "0e-4096", true},
		{SchemaProperty{Type: SchemaInteger, Minimum: Number("18446744073709551616")}, "18446744073709551616", true},
		{SchemaProperty{Type: SchemaNumber, Maximum: Number("1e-4096")}, "2e-4096", false},
	} {
		s := Schema{Properties: map[string]SchemaProperty{"n": tc.property}}
		if err := ValidateJSONValue(s, []byte(`{"n":`+tc.number+`}`)); (err == nil) != tc.valid {
			t.Fatalf("%s: valid=%v, got %v", tc.number, tc.valid, err)
		}
	}
}

func TestRawInstanceBudgetCountsUnconstrainedValues(t *testing.T) {
	// Open object declaration costs three work units. 577 instance nodes fit
	// the existing squared work guard; 578 exceed it. Root and list add two.
	for _, count := range []int{575, 576} {
		raw := []byte(`{"opaque":` + schemaTestNullArray(count) + `}`)
		if err := ValidateJSON(raw); err != nil {
			t.Fatalf("raw wire should fit: %v", err)
		}
		wantLimit := count > 575
		if err := ValidateJSONValue(Schema{}, raw); wantLimit && !errors.Is(err, ErrLimit) || !wantLimit && err != nil {
			t.Fatalf("%d children: want limit=%v, got %v", count, wantLimit, err)
		}
	}
}

func TestTaggedLargeArrayRetainsItemAssertions(t *testing.T) {
	schema := Schema{
		Properties: map[string]SchemaProperty{"names": {
			Type:  SchemaArray,
			Items: &SchemaProperty{Type: SchemaString, MinLength: new(uint64(1))},
		}},
		Required: []string{"names"},
	}
	names := make([]schemaTestTagged, 5000)
	for i := range names {
		names[i] = schemaTestTagged{kind: "string", text: "name"}
	}
	value := schemaTestObject(map[string]schemaTestTagged{"names": {kind: "list", list: names}})
	if err := ValidateInstance(schema, value, schemaTestAccessor); err != nil {
		t.Fatalf("large native value rejected: %v", err)
	}
	names[len(names)-1].text = ""
	if err := ValidateInstance(schema, value, schemaTestAccessor); err == nil || errors.Is(err, ErrLimit) {
		t.Fatalf("want assertion failure on last item, got %v", err)
	}
}

func TestTaggedSmallObjectsDoNotScanWideOptionalSchemas(t *testing.T) {
	properties := map[string]SchemaProperty{"name": {Type: SchemaString}}
	for i := range 1200 {
		properties["optional"+strconv.Itoa(i)] = SchemaProperty{Type: SchemaString}
	}
	schema := Schema{Properties: map[string]SchemaProperty{"rows": {
		Type:  SchemaArray,
		Items: &SchemaProperty{Type: SchemaObject, Properties: properties, Required: []string{"name"}},
	}}}
	row := schemaTestObject(map[string]schemaTestTagged{"name": {kind: "string", text: "report"}})
	items := make([]schemaTestTagged, 1200)
	for i := range items {
		items[i] = row
	}
	value := schemaTestObject(map[string]schemaTestTagged{"rows": {kind: "list", list: items}})
	if err := ValidateInstance(schema, value, schemaTestAccessor); err != nil {
		t.Fatalf("small rows with wide optional schema rejected: %v", err)
	}
	items[len(items)-1] = schemaTestObject(map[string]schemaTestTagged{"name": {kind: "bool"}})
	if err := ValidateInstance(schema, value, schemaTestAccessor); err == nil || errors.Is(err, ErrLimit) {
		t.Fatalf("want type rejection for present property, got %v", err)
	}
}

func TestTaggedNumericWorkCountsExactComparisonCost(t *testing.T) {
	makeSchema := func(bound string) Schema {
		return Schema{Properties: map[string]SchemaProperty{"samples": {
			Type:  SchemaArray,
			Items: &SchemaProperty{Type: SchemaNumber, Maximum: Number(bound)},
		}}}
	}
	samples := make([]schemaTestTagged, 512)
	for i := range samples {
		samples[i] = schemaTestTagged{kind: "double", double: math.SmallestNonzeroFloat64}
	}
	value := func(count int) schemaTestTagged {
		return schemaTestObject(map[string]schemaTestTagged{"samples": {kind: "list", list: samples[:count]}})
	}
	if err := ValidateInstance(makeSchema("1"), value(len(samples)), schemaTestAccessor); err != nil {
		t.Fatalf("ordinary bound and full array must fit: %v", err)
	}
	highPrecision := makeSchema("1e4096")
	if err := ValidateInstance(highPrecision, value(8), schemaTestAccessor); err != nil {
		t.Fatalf("small array with expensive bound must fit: %v", err)
	}
	if err := ValidateInstance(highPrecision, value(len(samples)), schemaTestAccessor); !errors.Is(err, ErrLimit) {
		t.Fatalf("want exact arithmetic work limit, got %v", err)
	}
}

func TestCompiledSchemaIsIndependentOfDeclaration(t *testing.T) {
	var schema Schema
	if err := json.Unmarshal([]byte(schemaTestNested), &schema); err != nil {
		t.Fatal(err)
	}
	validator, err := CompileSchema(schema)
	if err != nil {
		t.Fatal(err)
	}
	*schema.AdditionalProperties = true
	schema.Required[0] = "changed"
	items := schema.Properties["items"].Items
	items.Required[0] = "changed"
	name := items.Properties["name"]
	name.Enum[0] = "changed"
	*name.MinLength = 4
	n := items.Properties["n"]
	*n.Minimum = "1"
	*n.Maximum = "2"
	delete(items.Properties, "enabled")
	delete(schema.Properties, "items")

	if err := validator.ValidateJSON([]byte(schemaTestNestedInput)); err != nil {
		t.Fatalf("mutating declaration changed compiled assertions: %v", err)
	}
	value := schemaTestNestedValue()
	if err := ValidateCompiledInstance(validator, value, schemaTestAccessor); err != nil {
		t.Fatalf("compiled tagged assertions changed: %v", err)
	}
	value.object["items"].list[0].object["n"] = schemaTestTagged{kind: "uint64", text: "9007199254740992"}
	if err := ValidateCompiledInstance(validator, value, schemaTestAccessor); err == nil {
		t.Fatal("compiled tagged validator lost exact lower bound")
	}
	for _, raw := range []string{
		`{"items":[{"name":"a😀","n":9007199254740993,"enabled":true}],"extra":null}`,
		`{"items":[{"name":"a😀","n":9007199254740992,"enabled":true}]}`,
	} {
		if err := validator.ValidateJSON([]byte(raw)); err == nil {
			t.Fatalf("compiled validator lost an assertion: %s", raw)
		}
	}
}

func TestInstancesCannotBypassInvalidDeclarations(t *testing.T) {
	s := Schema{Properties: map[string]SchemaProperty{"omitted": {Type: SchemaBoolean, Maximum: Number("2")}}}
	if err := ValidateJSONValue(s, []byte(`{}`)); err == nil {
		t.Fatal("raw validation accepted invalid unused declaration")
	}
	if err := ValidateInstance(s, schemaTestObject(nil), schemaTestAccessor); err == nil {
		t.Fatal("tagged validation accepted invalid unused declaration")
	}
}
