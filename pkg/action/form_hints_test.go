package action_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
)

func scale(property action.SchemaProperty) action.Descriptor {
	closed := false
	return action.Descriptor{
		ID: "scale", Label: "Scale", Scope: action.ScopeInstance, Effect: action.EffectWrite, FormState: "read-scale",
		ParamsSchema: &action.Schema{
			Properties:           map[string]action.SchemaProperty{"replicas": property},
			AdditionalProperties: &closed,
		},
	}
}

// A default is shown to a person as what the action will do, so one the action could not take is refused,
// and no default at all stays apart from false and zero.
func TestSchemaDefaultIsOfItsProperty(t *testing.T) {
	const (
		boolean, integer, number = action.SchemaBoolean, action.SchemaInteger, action.SchemaNumber
		text, object, array      = action.SchemaString, action.SchemaObject, action.SchemaArray
	)
	type prop = action.SchemaProperty
	raw := func(value string) json.RawMessage { return json.RawMessage(value) }
	for name, test := range map[string]struct {
		property action.SchemaProperty
		admitted bool
	}{
		"none":            {prop{Type: boolean}, true},
		"false":           {prop{Type: boolean, Default: raw(`false`)}, true},
		"zero":            {prop{Type: integer, Default: raw(`0`)}, true},
		"in the enum":     {prop{Type: text, Enum: []string{"a"}, Default: raw(`"a"`)}, true},
		"not in the enum": {prop{Type: text, Enum: []string{"a"}, Default: raw(`"b"`)}, false},
		"of another type": {prop{Type: boolean, Default: raw(`"false"`)}, false},
		"a fraction":      {prop{Type: integer, Default: raw(`1.5`)}, false},
		"below minimum":   {prop{Type: integer, Minimum: action.Number("1"), Default: raw(`0`)}, false},
		"null":            {prop{Type: text, Default: raw(`null`)}, false},
		"two values":      {prop{Type: integer, Default: raw(`1,2`)}, false},
		"a second member": {prop{Type: integer, Default: raw(`1,"x":2`)}, false},
		"too short":       {prop{Type: text, MinLength: new(uint64(2)), Default: raw(`"a"`)}, false},
		"past int64":      {prop{Type: integer, Default: raw(`18446744073709551615`)}, true},
		"past uint64":     {prop{Type: integer, Default: raw(`18446744073709551616`)}, false},
		"past doubles":    {prop{Type: number, Default: raw(`1e400`)}, false},
		"of an object":    {prop{Type: object, Default: raw(`1`)}, false},
		"of items":        {prop{Type: array, Items: &prop{Type: integer, Default: raw(`1`)}}, false},
		"a title":         {prop{Type: boolean, Title: "Force it"}, true},
		"a long title":    {prop{Type: boolean, Title: strings.Repeat("t", 65)}, false},
		"two lines":       {prop{Type: boolean, Title: "Force\nit"}, false},
		"turned text":     {prop{Type: boolean, Title: "Keep \u202edeleteF"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			err := action.Validate(scale(test.property))
			if (err == nil) != test.admitted {
				t.Fatalf("admitted=%v, want %v: %v", err == nil, test.admitted, err)
			}
		})
	}
}

func TestFormHintsTravelAndCanBeLeftOut(t *testing.T) {
	full := scale(action.SchemaProperty{Type: action.SchemaInteger, Title: "Replicas", Default: json.RawMessage(`1`)})
	raw, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	var read action.Descriptor
	if err = json.Unmarshal(raw, &read); err != nil {
		t.Fatal(err)
	}
	property := read.ParamsSchema.Properties["replicas"]
	if read.FormState != "read-scale" || property.Title != "Replicas" || string(property.Default) != "1" {
		t.Fatalf("hints were lost: %s", raw)
	}

	plain := full.WithoutFormHints()
	stripped := plain.ParamsSchema.Properties["replicas"]
	if plain.FormState != "" || stripped.Title != "" || stripped.Default != nil {
		t.Fatalf("hints were kept: %+v", plain)
	}
	if kept := full.ParamsSchema.Properties["replicas"]; kept.Title != "Replicas" || kept.Default == nil {
		t.Fatal("the declaration itself was changed")
	}
}

// A required property is always sent, so a default for it would name what never happens.
func TestARequiredPropertyHasNoDefault(t *testing.T) {
	descriptor := scale(action.SchemaProperty{Type: action.SchemaInteger, Default: json.RawMessage(`1`)})
	descriptor.ParamsSchema.Required = []string{"replicas"}
	if action.Validate(descriptor) == nil {
		t.Fatal("admitted")
	}
}

// A title is a label: an empty one on the wire is refused, and not read as none.
func TestAnEmptyTitleIsRefused(t *testing.T) {
	var schema action.Schema
	const titled = `{"type":"object","properties":{"a":{"type":"boolean","title":""}}}`
	if err := json.Unmarshal([]byte(titled), &schema); err == nil {
		t.Fatalf("admitted: %+v", schema)
	}
}

// Every depth is stripped for a host that does not read the hints.
func TestHintsAreLeftOutAtEveryDepth(t *testing.T) {
	leaf := action.SchemaProperty{Type: action.SchemaBoolean, Title: "Leaf", Default: json.RawMessage(`true`)}
	titled := action.SchemaProperty{Type: action.SchemaBoolean, Title: "Item"}
	full := scale(action.SchemaProperty{Type: action.SchemaObject, Properties: map[string]action.SchemaProperty{
		"deep": {Type: action.SchemaObject, Properties: map[string]action.SchemaProperty{"leaf": leaf}},
		"list": {Type: action.SchemaArray, Items: &action.SchemaProperty{Type: action.SchemaArray, Items: &titled}},
		"rows": {
			Type: action.SchemaArray,
			Items: &action.SchemaProperty{
				Type:       action.SchemaObject,
				Properties: map[string]action.SchemaProperty{"leaf": leaf},
			},
		},
	}})
	full.OutputSchema = &action.Schema{Properties: map[string]action.SchemaProperty{"out": titled}}
	full.Streaming, full.ProgressSchema = true, &action.Schema{
		Properties: map[string]action.SchemaProperty{"step": titled},
	}
	raw, err := json.Marshal(full.WithoutFormHints())
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range []string{`"title"`, `"default"`, `"formState"`} {
		if strings.Contains(string(raw), member) {
			t.Errorf("%s was left in %s", member, raw)
		}
	}
	if !full.ParamsSchema.HasFormHints() || full.WithoutFormHints().ParamsSchema.HasFormHints() {
		t.Error("HasFormHints does not follow the depths")
	}
	if kept, _ := json.Marshal(full); !strings.Contains(string(kept), `"title":"Leaf"`) {
		t.Error("the declaration itself was changed")
	}
}

// A default is written HTML-escaped, which is up to six times its text: the budget counts what is written.
func TestADefaultIsBudgetedAsItIsWritten(t *testing.T) {
	written := json.RawMessage(`"<&>` + "\u2028" + `"`)
	descriptor := scale(action.SchemaProperty{Type: action.SchemaString, Default: written})
	raw, err := json.Marshal(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	size, err := action.DescriptorJSONSize(descriptor)
	if err != nil || size != len(raw) {
		t.Fatalf("size %d, %v, but %d bytes are written: %s", size, err, len(raw), raw)
	}
	long := json.RawMessage(`"` + strings.Repeat("<", 200_000) + `"`)
	if action.Validate(scale(action.SchemaProperty{Type: action.SchemaString, Default: long})) == nil {
		t.Fatal("a declaration that its own reader refuses was admitted")
	}
}

// A run is given the double nearest to the written default, and the bounds are compared with that double exactly.
func TestADefaultWhoseDoubleCrossesABoundIsRefused(t *testing.T) {
	for name, property := range map[string]action.SchemaProperty{
		"above the maximum": {Type: action.SchemaNumber, Maximum: action.Number("0.1"), Default: json.RawMessage(`0.1`)},
		"below the minimum": {Type: action.SchemaNumber, Minimum: action.Number("0.7"), Default: json.RawMessage(`0.7`)},
	} {
		if action.Validate(scale(property)) == nil {
			t.Errorf("%s: a default that the run would be refused was admitted", name)
		}
	}
}

// A root has no label of its own, and one that was read and dropped would pass a reader that refuses titles.
func TestASchemaRootTakesNoTitle(t *testing.T) {
	var schema action.Schema
	if err := json.Unmarshal([]byte(`{"type":"object","title":"Label"}`), &schema); err == nil {
		t.Fatalf("the title was dropped: %#v", schema)
	}
}
