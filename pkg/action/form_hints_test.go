package action_test

import (
	"encoding/json"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
)

func scale(property action.SchemaProperty) action.Descriptor {
	closed := false
	return action.Descriptor{
		ID: "scale", Label: "Scale", Scope: action.ScopeInstance, Effect: action.EffectWrite, FormState: "read-scale",
		ParamsSchema: &action.Schema{Properties: map[string]action.SchemaProperty{"replicas": property}, AdditionalProperties: &closed},
	}
}

// A default is shown to a person as what the action will do, so one the action could not take is refused,
// and no default at all stays apart from false and zero.
func TestSchemaDefaultIsOfItsProperty(t *testing.T) {
	for name, test := range map[string]struct {
		property action.SchemaProperty
		admitted bool
	}{
		"none":            {action.SchemaProperty{Type: action.SchemaBoolean}, true},
		"false":           {action.SchemaProperty{Type: action.SchemaBoolean, Default: json.RawMessage(`false`)}, true},
		"zero":            {action.SchemaProperty{Type: action.SchemaInteger, Default: json.RawMessage(`0`)}, true},
		"in the enum":     {action.SchemaProperty{Type: action.SchemaString, Enum: []string{"a"}, Default: json.RawMessage(`"a"`)}, true},
		"not in the enum": {action.SchemaProperty{Type: action.SchemaString, Enum: []string{"a"}, Default: json.RawMessage(`"b"`)}, false},
		"of another type": {action.SchemaProperty{Type: action.SchemaBoolean, Default: json.RawMessage(`"false"`)}, false},
		"a fraction":      {action.SchemaProperty{Type: action.SchemaInteger, Default: json.RawMessage(`1.5`)}, false},
		"below minimum":   {action.SchemaProperty{Type: action.SchemaInteger, Minimum: action.Number("1"), Default: json.RawMessage(`0`)}, false},
		"null":            {action.SchemaProperty{Type: action.SchemaString, Default: json.RawMessage(`null`)}, false},
		"two values":      {action.SchemaProperty{Type: action.SchemaInteger, Default: json.RawMessage(`1,2`)}, false},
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

// What a plugin does not know it leaves out, and a host must not read that as zero.
func TestFormStateKeepsUnknownApartFromZero(t *testing.T) {
	state, err := action.ParseFormState([]byte(`{"fields":{"replicas":{"current":0,"maximum":8,"setBy":"HorizontalPodAutoscaler web","later":1}},"progress":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	field := state.Fields["replicas"]
	if field.Current == nil || *field.Current != "0" || field.Minimum != nil {
		t.Fatalf("absent and zero were mixed up: %+v", field)
	}
	if _, err = action.ParseFormState([]byte(`{"fields":{"replicas":{"minimum":3,"maximum":2}}}`)); err == nil {
		t.Fatal("a range that holds nothing was admitted")
	}
}
