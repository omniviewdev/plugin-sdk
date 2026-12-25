package resourcev2

import (
	"fmt"
	"math/big"
	"strconv"

	"github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

// The bounds of a FormState.
const (
	maxFormStateFields  = 256
	maxFormStateCurrent = 4 << 10
	maxFormStateUnit    = 32
	maxFormStateSetBy   = 253
)

// The members of a FormState as a Value.
const (
	formStateFields  = "fields"
	formStateCurrent = "current"
	formStateMinimum = "minimum"
	formStateMaximum = "maximum"
	formStateUnit    = "unit"
	formStateSetBy   = "setBy"
)

// FormState is what the action that action.Descriptor.FormState names answers, as its result: what is true now of the
// one object the form is about. Fields are keyed by the property names of the asking action's ParamsSchema; a property
// with no entry has no state. A handler returns FormState.Value, and a host reads it with ParseFormState. As a Value it
// is a map whose "fields" member is a map of maps, and a host ignores members it does not know, so that later members
// need no new feature.
type FormState struct {
	Fields map[string]FieldState
}

// FieldState is what is known of one field now. Every member is optional, and an absent one is not known: it is never
// zero, false or "no limit".
type FieldState struct {
	// Current is the value the object has now, a scalar of the property's own type: bool, string, int64 or uint64 for an
	// integer, and also double for a number.
	Current *Value
	// Minimum and Maximum narrow the schema's bounds of a numeric property for this object: an autoscaler's range, say.
	// They say what will hold, not what the action refuses. Current may stand outside them.
	Minimum *Value
	Maximum *Value
	// Unit is what the numbers count ("replicas"): one line of plain text of at most 32 bytes.
	Unit string
	// SetBy names what will set the value back into Minimum and Maximum when a run leaves them ("HorizontalPodAutoscaler
	// web"), in one line of plain text of at most 253 bytes. It is stated only where the plugin has read it.
	SetBy string
}

// Value is the state as the result of an action. It refuses what a host would refuse.
func (s FormState) Value() (Value, error) {
	if len(s.Fields) > maxFormStateFields {
		return Value{}, invalid("form state has too many fields")
	}
	fields := make(map[string]Value, len(s.Fields))
	for name, field := range s.Fields {
		if err := field.validate(); err != nil {
			return Value{}, invalid(fmt.Sprintf("form state field %q: %s", name, err))
		}
		members := map[string]Value{}
		numbers := map[string]*Value{
			formStateCurrent: field.Current, formStateMinimum: field.Minimum, formStateMaximum: field.Maximum,
		}
		for member, value := range numbers {
			if value != nil {
				members[member] = *value
			}
		}
		for member, value := range map[string]string{formStateUnit: field.Unit, formStateSetBy: field.SetBy} {
			if value != "" {
				members[member] = Value{Kind: valueKindString, String: value}
			}
		}
		fields[name] = Value{Kind: valueKindMap, Map: members}
	}
	return Value{Kind: valueKindMap, Map: map[string]Value{formStateFields: {Kind: valueKindMap, Map: fields}}}, nil
}

// ParseFormState reads and admits the result of the action that fills the form of an action with params. A result
// without fields is not a state. An entry that names no property is left out, and a member of another type than its
// property's refuses the state.
func ParseFormState(result Value, params sdkaction.Schema) (FormState, error) {
	if err := ValidateValue(result); err != nil {
		return FormState{}, err
	}
	fields, ok := result.Map[formStateFields]
	if result.Kind != valueKindMap || !ok || fields.Kind != valueKindMap {
		return FormState{}, invalid("form state has no fields")
	}
	if len(fields.Map) > maxFormStateFields {
		return FormState{}, invalid("form state has too many fields")
	}
	state := FormState{Fields: make(map[string]FieldState, len(fields.Map))}
	for name, entry := range fields.Map {
		property, known := params.Properties[name]
		if !known {
			continue
		}
		field, err := parseFieldState(entry)
		if err == nil {
			err = field.fits(property.Type)
		}
		if err != nil {
			return FormState{}, invalid(fmt.Sprintf("form state field %q: %s", name, err))
		}
		state.Fields[name] = field
	}
	return state, nil
}

func parseFieldState(entry Value) (FieldState, error) {
	var field FieldState
	if entry.Kind != valueKindMap {
		return field, invalid("not a map")
	}
	scalars := map[string]**Value{
		formStateCurrent: &field.Current, formStateMinimum: &field.Minimum, formStateMaximum: &field.Maximum,
	}
	for member, into := range scalars {
		if value, ok := entry.Map[member]; ok {
			*into = &value
		}
	}
	for member, into := range map[string]*string{formStateUnit: &field.Unit, formStateSetBy: &field.SetBy} {
		if value, stated := entry.Map[member]; stated {
			if value.Kind != valueKindString || value.String == "" {
				return field, invalid(member + " is not text")
			}
			*into = value.String
		}
	}
	return field, field.validate()
}

// validate holds a field to what any property could show.
func (f FieldState) validate() error {
	if err := validateCurrent(f.Current); err != nil {
		return err
	}
	if err := validateBounds(f.Minimum, f.Maximum); err != nil {
		return err
	}
	for _, text := range []struct {
		value string
		most  int
	}{{f.Unit, maxFormStateUnit}, {f.SetBy, maxFormStateSetBy}} {
		if text.value != "" && (len(text.value) > text.most || !credentialwire.ValidPresentation(text.value)) {
			return invalid("unit and setBy are each one short line of plain text")
		}
	}
	return nil
}

func validateCurrent(current *Value) error {
	if current == nil {
		return nil
	}
	switch current.Kind {
	case valueKindBool, valueKindInt64, valueKindUint64, valueKindDouble:
	case valueKindString:
		if len(current.String) > maxFormStateCurrent {
			return invalid("current is too long")
		}
	default:
		return invalid("current is not a scalar")
	}
	return ValidateValue(*current)
}

func validateBounds(minimum, maximum *Value) error {
	var bounds [2]*big.Rat
	for i, bound := range []*Value{minimum, maximum} {
		if bound == nil {
			continue
		}
		if err := ValidateValue(*bound); err != nil {
			return err
		}
		if bounds[i] = exactNumber(*bound); bounds[i] == nil {
			return invalid("a bound is not a number")
		}
	}
	if bounds[0] != nil && bounds[1] != nil && bounds[0].Cmp(bounds[1]) > 0 {
		return invalid("minimum is above maximum")
	}
	return nil
}

// fits holds a field to the type of the property it is about.
func (f FieldState) fits(typ sdkaction.SchemaType) error {
	numeric := typ == sdkaction.SchemaInteger || typ == sdkaction.SchemaNumber
	whole := func(v *Value) bool { return v.Kind == valueKindInt64 || v.Kind == valueKindUint64 }
	if c := f.Current; c != nil {
		ok := typ == sdkaction.SchemaBoolean && c.Kind == valueKindBool ||
			typ == sdkaction.SchemaString && c.Kind == valueKindString ||
			typ == sdkaction.SchemaInteger && whole(c) ||
			typ == sdkaction.SchemaNumber && (whole(c) || c.Kind == valueKindDouble)
		if !ok {
			return invalid("current is not of the property's type")
		}
	}
	for _, bound := range []*Value{f.Minimum, f.Maximum} {
		if bound != nil && (!numeric || typ == sdkaction.SchemaInteger && !whole(bound)) {
			return invalid("a bound does not fit the property's type")
		}
	}
	return nil
}

// exactNumber is a numeric Value without loss, and nil for any other.
func exactNumber(v Value) *big.Rat {
	switch v.Kind {
	case valueKindInt64, valueKindUint64:
		text := v.Int
		if v.Kind == valueKindUint64 {
			text = v.Uint
		}
		exact, ok := new(big.Rat).SetString(text)
		if !ok {
			return nil
		}
		return exact
	case valueKindDouble:
		exact, _ := new(big.Rat).SetString(strconv.FormatFloat(v.Double, 'g', -1, 64))
		return exact
	default:
		return nil
	}
}
