package action

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"unicode/utf8"
)

// The bounds of a FormState.
const (
	maxFormStateFields = 256
	maxFormStateBytes  = 64 << 10
	maxFormStateUnit   = 32
	maxFormStateSetBy  = 253
)

// FormState is what the action that Descriptor.FormState names answers, as its result: what is true now
// of the object the form is about. Fields are keyed by the property names of the asking action's
// ParamsSchema; a property with no entry has no state. A host reads it, never sends it back, and
// ignores members it does not know, so that later members need no new feature.
type FormState struct {
	Fields map[string]FieldState `json:"fields,omitempty"`
}

// FieldState is what is known of one field now. Every member is optional and an absent one is not
// known: it is never zero, false or "no limit".
type FieldState struct {
	// Current is the value the object has now. A form opens on it, and sends it only if the person
	// changes the field.
	Current *json.Number `json:"current,omitempty"`
	// Minimum and Maximum narrow the schema's bounds for this object: an autoscaler's range, say. They
	// say what will hold, not what the action refuses.
	Minimum *json.Number `json:"minimum,omitempty"`
	Maximum *json.Number `json:"maximum,omitempty"`
	// Unit is what the numbers count ("replicas").
	Unit string `json:"unit,omitempty"`
	// SetBy names what will set the value back into Minimum and Maximum when a run leaves them
	// ("HorizontalPodAutoscaler web"). It is stated only where the plugin has read it.
	SetBy string `json:"setBy,omitempty"`
}

// ParseFormState reads and admits a FormState from the JSON text of an action's result.
func ParseFormState(data []byte) (FormState, error) {
	if len(data) > maxFormStateBytes {
		return FormState{}, errors.New("form state is too large")
	}
	var state FormState
	if err := json.Unmarshal(data, &state); err != nil {
		return FormState{}, fmt.Errorf("form state: %w", err)
	}
	return state, state.Validate()
}

// Validate reports whether a host shows the state.
func (s FormState) Validate() error {
	if len(s.Fields) > maxFormStateFields {
		return errors.New("form state has too many fields")
	}
	for name, field := range s.Fields {
		if err := field.validate(); err != nil {
			return fmt.Errorf("form state field %q: %w", name, err)
		}
	}
	return nil
}

func (f FieldState) validate() error {
	var bounds [2]*big.Rat
	for i, number := range []*json.Number{f.Minimum, f.Maximum, f.Current} {
		if number == nil {
			continue
		}
		if err := checkSchemaNumber(string(*number)); err != nil {
			return err
		}
		exact, ok := new(big.Rat).SetString(string(*number))
		if !ok {
			return errors.New("not a number")
		}
		// The current value may stand outside the bounds: an autoscaler that has not acted yet.
		if i < len(bounds) {
			bounds[i] = exact
		}
	}
	if bounds[0] != nil && bounds[1] != nil && bounds[0].Cmp(bounds[1]) > 0 {
		return errors.New("minimum is above maximum")
	}
	for _, text := range []struct {
		value string
		most  int
	}{{f.Unit, maxFormStateUnit}, {f.SetBy, maxFormStateSetBy}} {
		if !utf8.ValidString(text.value) || utf8.RuneCountInString(text.value) > text.most {
			return errors.New("text is too long or not UTF-8")
		}
	}
	return nil
}
