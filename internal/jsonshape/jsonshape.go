// Package jsonshape declares the JSON shape of a Go type that writes its own JSON.
//
// A type with a MarshalJSON method is not described by its struct tags: the method decides which members exist and
// which are always there. The package that owns such a type declares its shape next to the encoder, with Declare, and
// verifies the declaration against real encodings with Check, in the package's own tests. The contract generator
// reads the declarations, never the tags of such a type, and refuses a type that writes itself and has none.
package jsonshape

import (
	"bytes"
	"encoding"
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

//nolint:gochecknoglobals // The registry of wire types, written by the init of the packages that declare.
var wires = map[string]reflect.Type{}

// DeclareWire declares the shape of a type that is private to the package that encodes it, and names it so that the
// contract generator can reach it: a request or reply whose wire type is not exported. The name is the package path
// from the module root, a dot and the type name. A name is used once; a second use panics, as Declare does.
func DeclareWire(name string, t reflect.Type, shape Shape) {
	if _, twice := wires[name]; twice {
		panic("jsonshape: the wire " + name + " is declared twice")
	}
	Declare(t, shape)
	wires[name] = t
}

// Wire returns the type declared under a name by DeclareWire.
func Wire(name string) (reflect.Type, bool) {
	t, ok := wires[name]
	return t, ok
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

// kindNull is the JSON kind of null, which an absent pointer or list writes.
const kindNull = "null"

// maxCheckDepth bounds how far Check follows what a member holds; a document that nests deeper is checked to this
// depth and no further.
const maxCheckDepth = 16

// Check compares a shape with real encodings, and says what differs. For an object: every encoding is an object, no
// encoding has a member that the shape does not declare, every declared member is in some encoding, and a member that
// is not optional is in every encoding; and the kind of each member's value is the kind of its Go type. The members
// of what a member holds are checked the same way, through lists, maps and pointers, to a fixed depth: against the
// declared shape of the type, or the shape of its struct tags for a struct that writes them, with the one difference
// that a nested member that no encoding has is not an error (a nested type's own declaration is checked for that).
// For another value: each encoding is one of the kinds the shape names. Messages name members and kinds, never a
// value.
func Check(shape Shape, encodings ...[]byte) error {
	if len(encodings) == 0 {
		return errors.New("jsonshape: no encoding to check the shape against")
	}
	return check(shape, encodings, true, 0)
}

// Conforms is Check without the demand that every declared member is in some encoding: it asks only that each
// encoding is of the shape, with no member the shape lacks, every required member, and every member of the kind of its
// type, nested to the same depth. It is for a single real document, such as a request, and the shape of the type that
// the document is meant to be.
func Conforms(shape Shape, encodings ...[]byte) error {
	if len(encodings) == 0 {
		return errors.New("jsonshape: no encoding to check the shape against")
	}
	return check(shape, encodings, false, 0)
}

// ShapeOf is the declared shape of a type, or the shape of its struct tags for a struct that has none declared.
func ShapeOf(t reflect.Type) (Shape, bool) {
	t = indirect(t)
	if shape, declared := Lookup(t); declared {
		return shape, true
	}
	if t.Kind() == reflect.Struct && !WritesItself(t) && !IsStandard(t) {
		return Tags(t), true
	}
	return Shape{}, false
}

func check(shape Shape, encodings [][]byte, coverage bool, depth int) error {
	if shape.Value != "" {
		if err := checkValue(shape.Value, encodings); err != nil {
			return err
		}
		if shape.Elem != nil {
			return checkNested(reflect.SliceOf(shape.Elem), encodings, depth)
		}
		return nil
	}
	seen := map[string]int{}
	for _, encoding := range encodings {
		if err := checkObject(shape, encoding, seen, depth); err != nil {
			return err
		}
	}
	var problems []string
	for _, member := range shape.Members {
		switch count := seen[member.Name]; {
		case count == 0 && coverage:
			problems = append(problems, fmt.Sprintf("the member %q is in no encoding", member.Name))
		case count != 0 && !member.Optional && count != len(encodings):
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

// checkObject checks one encoding against the members of a shape, counts the members it has, and checks what each
// holds.
func checkObject(shape Shape, encoding []byte, seen map[string]int, depth int) error {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(encoding, &object); err != nil {
		return errors.New("jsonshape: an encoding is not a JSON object")
	}
	for name, raw := range object {
		member, known := shape.member(name)
		if !known {
			return fmt.Errorf("jsonshape: an encoding has the member %q, which the shape does not declare", name)
		}
		if err := checkKind(member, raw); err != nil {
			return err
		}
		if member.Of != nil {
			if err := checkNested(member.Of, [][]byte{raw}, depth); err != nil {
				return err
			}
		}
		seen[name]++
	}
	return nil
}

func (s Shape) member(name string) (Member, bool) {
	for _, member := range s.Members {
		if member.Name == name {
			return member, true
		}
	}
	return Member{}, false
}

// elementsOf is the elements of each JSON array, or the values of each JSON object, of a list of documents.
func elementsOf(values [][]byte, array bool) ([][]byte, error) {
	var out [][]byte
	for _, value := range nonNull(values) {
		if array {
			var list []json.RawMessage
			if json.Unmarshal(value, &list) != nil {
				return nil, errors.New("jsonshape: a value of a list type is not a JSON array")
			}
			for _, element := range list {
				out = append(out, element)
			}
			continue
		}
		var object map[string]json.RawMessage
		if json.Unmarshal(value, &object) != nil {
			return nil, errors.New("jsonshape: a value of a map type is not a JSON object")
		}
		for _, entry := range object {
			out = append(out, entry)
		}
	}
	return out, nil
}

// checkNested checks the values of a member of Go type of against the shape of that type: a list's elements and a
// map's values one by one, a struct by its declared shape or its tags. A value that is null, a type that writes itself
// without a declaration, and a type of the standard library are not checked.
func checkNested(of reflect.Type, values [][]byte, depth int) error {
	if depth >= maxCheckDepth {
		return nil
	}
	t := indirect(of)
	if shape, declared := Lookup(t); declared {
		return check(shape, nonNull(values), false, depth+1)
	}
	switch t.Kind() { //nolint:exhaustive // Only the kinds that hold other values are followed.
	case reflect.Slice, reflect.Array, reflect.Map:
		elements, err := elementsOf(values, t.Kind() != reflect.Map)
		if err != nil {
			return err
		}
		return checkNested(t.Elem(), elements, depth+1)
	case reflect.Struct:
		if !WritesItself(t) && !IsStandard(t) {
			return check(Tags(t), nonNull(values), false, depth+1)
		}
	}
	return nil
}

func nonNull(values [][]byte) [][]byte {
	out := make([][]byte, 0, len(values))
	for _, value := range values {
		if kindOf(bytes.TrimSpace(value)) != kindNull {
			out = append(out, value)
		}
	}
	return out
}

// WritesItself is whether encoding/json asks the type, or a pointer to it, for its own text.
func WritesItself(t reflect.Type) bool {
	marshalers := []reflect.Type{reflect.TypeFor[json.Marshaler](), reflect.TypeFor[encoding.TextMarshaler]()}
	for _, marshaler := range marshalers {
		if t.Implements(marshaler) || reflect.PointerTo(t).Implements(marshaler) {
			return true
		}
	}
	return false
}

// IsStandard is whether a type comes from the standard library, whose paths have no dot in the first element, or is
// predeclared. A type made by reflect.StructOf has no name and is not.
func IsStandard(t reflect.Type) bool {
	if t.PkgPath() == "" {
		return t.Name() != ""
	}
	first, _, _ := strings.Cut(t.PkgPath(), "/")
	return !strings.Contains(first, ".")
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
		return kindNull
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
	if member.Of == nil || got == kindNull {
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
