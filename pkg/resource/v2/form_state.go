package resourcev2

import (
	"fmt"
	"math/big"

	"github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

// The bounds of a FormState.
const (
	maxFormStateFields  = 256
	maxFormStateCurrent = 4 << 10
	maxFormStateUnit    = 32
	maxFormStateSetBy   = 253
	maxFormFacts        = 8
	maxFormFactValue    = 64
	maxFormFactDetail   = 253
)

// The members of a FormState as a Value.
const (
	formStateFields  = "fields"
	formStateCurrent = "current"
	formStateMinimum = "minimum"
	formStateMaximum = "maximum"
	formStateUnit    = "unit"
	formStateSetBy   = "setBy"
	formStateFacts   = "facts"
	formFactValue    = "value"
	formFactDetail   = "detail"
	formFactTone     = "tone"
)

// FormState is what the action that action.Descriptor.FormState names answers, as its result: what is true now of the
// one object the form is about. Fields are keyed by the property names of the asking action's ParamsSchema; a property
// with no entry has no state. A handler returns FormState.Value, and a host reads it with ParseFormState. As a Value it
// is a map whose "fields" member is a map of maps, and a host ignores members it does not know, so that later members
// need no new feature.
type FormState struct {
	Fields map[string]FieldState
	// Facts answers the lines about what the action would hit, by the keys that the read declares in its OutputSchema
	// (see [FormFactsSchema]). Every declared line is answered: what could not be read is said in its Value.
	Facts map[string]FormFact
}

// FormFact is one line about what the action would hit, which a form draws beside its fields.
type FormFact struct {
	// Value is what the line says ("3 Pods", "Not known"): one line of plain text of at most 64 bytes, with no angle
	// bracket and no space at either end.
	Value string
	// Detail says more where there is room for it: one such line of at most 253 bytes. Empty says nothing.
	Detail string
	// Tone marks a line that a person should see before pressing. Empty marks nothing.
	Tone FormFactTone
}

// FormFactTone is how a line of a form is marked.
type FormFactTone string

// The tones of a FormFact.
const (
	FormFactError   FormFactTone = "error"
	FormFactWarning FormFactTone = "warning"
)

// FormFactLine is a line that a read declares before it answers, so that the form has its lines when it opens.
type FormFactLine struct {
	// Key is the line's key in FormState.Facts.
	Key string
	// Title is what a person reads in front of the value: one line of at most 64 bytes.
	Title string
}

// FormFactsSchema is the OutputSchema of a form-state read that answers these lines, in this order. A host draws at
// most 8. A host that does not read the titles of a schema draws none, and ignores the answers.
func FormFactsSchema(lines ...FormFactLine) *sdkaction.Schema {
	facts := sdkaction.SchemaProperty{Type: sdkaction.SchemaObject, Properties: map[string]sdkaction.SchemaProperty{}}
	for _, line := range lines {
		facts.Properties[line.Key] = sdkaction.SchemaProperty{Type: sdkaction.SchemaObject, Title: line.Title}
		facts.Required = append(facts.Required, line.Key)
	}
	return &sdkaction.Schema{Properties: map[string]sdkaction.SchemaProperty{formStateFacts: facts}}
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
	result := map[string]Value{formStateFields: {Kind: valueKindMap, Map: fields}}
	if len(s.Facts) > 0 {
		facts, err := factsValue(s.Facts)
		if err != nil {
			return Value{}, err
		}
		result[formStateFacts] = facts
	}
	return Value{Kind: valueKindMap, Map: result}, nil
}

func factsValue(facts map[string]FormFact) (Value, error) {
	if len(facts) > maxFormFacts {
		return Value{}, invalid("form state has too many facts")
	}
	lines := make(map[string]Value, len(facts))
	for key, fact := range facts {
		if err := fact.validate(); err != nil {
			return Value{}, invalid(fmt.Sprintf("form state fact %q: %s", key, err))
		}
		members := map[string]Value{formFactValue: {Kind: valueKindString, String: fact.Value}}
		for member, value := range map[string]string{formFactDetail: fact.Detail, formFactTone: string(fact.Tone)} {
			if value != "" {
				members[member] = Value{Kind: valueKindString, String: value}
			}
		}
		lines[key] = Value{Kind: valueKindMap, Map: members}
	}
	return Value{Kind: valueKindMap, Map: lines}, nil
}

func (f FormFact) validate() error {
	if !factLine(f.Value, maxFormFactValue) || (f.Detail != "" && !factLine(f.Detail, maxFormFactDetail)) {
		return invalid("value and detail are each one short line of plain text")
	}
	if f.Tone != "" && f.Tone != FormFactError && f.Tone != FormFactWarning {
		return invalid("tone is error or warning")
	}
	return nil
}

func factLine(text string, most int) bool {
	return len(text) <= most && credentialwire.ValidPresentation(text)
}

// parseFacts reads the lines that a form can draw. One that it cannot draw is left out, as a host leaves it out;
// a tone of a later SDK is left out too, and the line stands without it.
func parseFacts(entry Value) map[string]FormFact {
	var facts map[string]FormFact
	for key, line := range entry.Map {
		fact := FormFact{Value: line.Map[formFactValue].String, Detail: line.Map[formFactDetail].String}
		if line.Kind != valueKindMap || !factLine(fact.Value, maxFormFactValue) || len(facts) == maxFormFacts {
			continue
		}
		if !factLine(fact.Detail, maxFormFactDetail) {
			fact.Detail = ""
		}
		if tone := FormFactTone(line.Map[formFactTone].String); tone == FormFactError || tone == FormFactWarning {
			fact.Tone = tone
		}
		if facts == nil {
			facts = map[string]FormFact{}
		}
		facts[key] = fact
	}
	return facts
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
	state := FormState{Fields: make(map[string]FieldState, len(fields.Map)), Facts: parseFacts(result.Map[formStateFacts])}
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
		return new(big.Rat).SetFloat64(v.Double) // as the schema validator reads a double
	default:
		return nil
	}
}
