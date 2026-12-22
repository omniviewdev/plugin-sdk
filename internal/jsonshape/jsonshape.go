// Package jsonshape declares the JSON shape of a Go type that writes its own JSON.
//
// A type with a MarshalJSON method is not described by its struct tags: the method decides which members exist and
// which are always there. The package that owns such a type declares its shape next to the encoder, with Declare, and
// verifies the declaration against real encodings with Check, in the package's own tests. The contract generator
// reads the declarations, never the tags of such a type, and refuses a type that writes itself and has none.
package jsonshape

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// Member is one member of a JSON object.
type Member struct {
	// Name is the member name.
	Name string
	// Of is the Go type of the member's value, so that the types it names are described in turn; nil is any JSON value.
	Of reflect.Type
	// Optional is a member that some encodings leave out.
	Optional bool
}

// Shape is what a type writes. An object lists its members. A value that is not an object names its JSON kinds,
// separated by |: string, number, bool, array, object or any.
type Shape struct {
	// Value is the JSON kind of a value that is not an object, or empty for an object.
	Value string
	// Members is the members of an object; the order is not part of the shape.
	Members []Member
	// Elem is the Go type of each element of a value that is an array, so that the type it names is described in turn.
	Elem reflect.Type
}

//nolint:gochecknoglobals // The registry of declarations, written by the init of the packages that declare.
var declared = map[reflect.Type]Shape{}

// Declare records the shape of a type. It is called from the init of the package that owns the type, once per type; a
// second declaration is a programming error and panics.
func Declare(t reflect.Type, shape Shape) {
	if _, twice := declared[t]; twice {
		panic("jsonshape: " + t.String() + " is declared twice")
	}
	declared[t] = shape
}

// Tags is the shape that encoding/json gives a struct from its tags: the tag decides the name (no tag: the field
// name), a field tagged "-" and an unexported field are not members, an embedded struct without a tag is inline, and
// omitempty or omitzero makes a member optional.
func Tags(t reflect.Type) Shape {
	var shape Shape
	appendTagMembers(&shape, t)
	return shape
}

func appendTagMembers(shape *Shape, t reflect.Type) {
	for i := range t.NumField() {
		field := t.Field(i)
		tag, hasTag := field.Tag.Lookup("json")
		name, options, _ := strings.Cut(tag, ",")
		switch {
		case tag == "-":
			continue
		case field.Anonymous && name == "" && indirect(field.Type).Kind() == reflect.Struct:
			appendTagMembers(shape, indirect(field.Type))
			continue
		case !field.IsExported():
			continue
		}
		if !hasTag || name == "" {
			name = field.Name
		}
		flags := strings.Split(options, ",")
		shape.Members = append(shape.Members, Member{
			Name: name, Of: field.Type, Optional: slicesContains(flags, "omitempty") || slicesContains(flags, "omitzero"),
		})
	}
}

// DeclareTags declares that a type, which has a MarshalJSON method, writes the members of its struct tags: the
// encoder validates or canonicalizes and then encodes a copy of the same struct. The declaration is as true as the
// encoder's own test says: Verify it.
func DeclareTags(t reflect.Type) { Declare(t, Tags(t)) }

// RoundTrip decodes each sample into a T and encodes it again, so that the encodings are the ones the type's own
// encoder writes, for samples that its own decoder accepts.
func RoundTrip[T any](samples ...string) ([][]byte, error) {
	encodings := make([][]byte, 0, len(samples))
	for _, sample := range samples {
		var value T
		if err := json.Unmarshal([]byte(sample), &value); err != nil {
			return nil, fmt.Errorf("jsonshape: a sample is not accepted by %s: %w", reflect.TypeFor[T](), err)
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil, fmt.Errorf("jsonshape: %s does not encode a sample: %w", reflect.TypeFor[T](), err)
		}
		encodings = append(encodings, encoded)
	}
	return encodings, nil
}

// Verify checks the declared shape of T against the encodings that RoundTrip makes of the samples.
func Verify[T any](samples ...string) error {
	shape, declared := Lookup(reflect.TypeFor[T]())
	if !declared {
		return fmt.Errorf("jsonshape: %s declares no shape", reflect.TypeFor[T]())
	}
	encodings, err := RoundTrip[T](samples...)
	if err != nil {
		return err
	}
	return Check(shape, encodings...)
}

// VerifyValues checks the declared shape of T against what encoding/json writes for the values, for a type whose
// values are easier to build than to spell as JSON.
func VerifyValues[T any](values ...T) error {
	shape, declared := Lookup(reflect.TypeFor[T]())
	if !declared {
		return fmt.Errorf("jsonshape: %s declares no shape", reflect.TypeFor[T]())
	}
	encodings := make([][]byte, 0, len(values))
	for _, value := range values {
		encoded, err := json.Marshal(value)
		if err != nil {
			return fmt.Errorf("jsonshape: %s does not encode a value: %w", reflect.TypeFor[T](), err)
		}
		encodings = append(encodings, encoded)
	}
	return Check(shape, encodings...)
}

// Lookup returns the declared shape of a type.
func Lookup(t reflect.Type) (Shape, bool) {
	shape, ok := declared[t]
	return shape, ok
}

// Check compares a shape with real encodings, and says what differs. For an object: every encoding is an object, no
// encoding has a member that the shape does not declare, every declared member is in some encoding, and a member that
// is not optional is in every encoding; and the kind of each member's value is the kind of its Go type. For another
// value: each encoding is one of the kinds the shape names. Messages name members and kinds, never a value.
func Check(shape Shape, encodings ...[]byte) error {
	if len(encodings) == 0 {
		return errors.New("jsonshape: no encoding to check the shape against")
	}
	if shape.Value != "" {
		return checkValue(shape.Value, encodings)
	}
	declaredMembers := map[string]Member{}
	for _, member := range shape.Members {
		declaredMembers[member.Name] = member
	}
	seen := map[string]int{}
	for _, encoding := range encodings {
		var object map[string]json.RawMessage
		if err := json.Unmarshal(encoding, &object); err != nil {
			return errors.New("jsonshape: an encoding is not a JSON object")
		}
		for name, raw := range object {
			member, known := declaredMembers[name]
			if !known {
				return fmt.Errorf("jsonshape: an encoding has the member %q, which the shape does not declare", name)
			}
			if err := checkKind(member, raw); err != nil {
				return err
			}
			seen[name]++
		}
	}
	var problems []string
	for _, member := range shape.Members {
		switch count := seen[member.Name]; {
		case count == 0:
			problems = append(problems, fmt.Sprintf("the member %q is in no encoding", member.Name))
		case !member.Optional && count != len(encodings):
			problems = append(problems,
				fmt.Sprintf("the member %q is not optional and is missing from an encoding", member.Name))
		}
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		return errors.New("jsonshape: " + strings.Join(problems, "; "))
	}
	return nil
}

func checkValue(kinds string, encodings [][]byte) error {
	allowed := strings.Split(kinds, "|")
	if slicesContains(allowed, "any") {
		return nil
	}
	for _, encoding := range encodings {
		if !slicesContains(allowed, kindOf(bytes.TrimSpace(encoding))) {
			return fmt.Errorf("jsonshape: an encoding is not of the kinds %s", kinds)
		}
	}
	return nil
}

func slicesContains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// kindOf is the JSON kind of an encoded value.
func kindOf(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	switch raw[0] {
	case '{':
		return "object"
	case '[':
		return "array"
	case '"':
		return "string"
	case 't', 'f':
		return "bool"
	case 'n':
		return "null"
	default:
		return "number"
	}
}

// goKind is the JSON kind that encoding/json writes for a Go type, or "" when the type decides for itself.
func goKind(t reflect.Type) string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() { //nolint:exhaustive // The kinds that encoding/json writes; the others decide for themselves.
	case reflect.String:
		return "string"
	case reflect.Bool:
		return "bool"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return "number"
	case reflect.Slice, reflect.Array:
		return "array"
	case reflect.Map, reflect.Struct:
		return "object"
	}
	return ""
}

func checkKind(member Member, raw json.RawMessage) error {
	got := kindOf(bytes.TrimSpace(raw))
	if member.Of == nil || got == "null" {
		return nil
	}
	of := indirect(member.Of)
	if _, custom := Lookup(of); custom || reflect.PointerTo(of).Implements(reflect.TypeFor[json.Marshaler]()) {
		return nil
	}
	if want := goKind(member.Of); want != "" && want != got {
		return fmt.Errorf("jsonshape: the member %q is a %s in an encoding and its type is a %s", member.Name, got, want)
	}
	return nil
}

func indirect(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}
