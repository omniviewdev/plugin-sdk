package contractgen

import (
	"encoding"
	"encoding/json"
	"fmt"
	"io/fs"
	"reflect"
	"slices"
	"strings"

	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/omniviewdev/plugin-sdk/internal/jsonshape"
)

// WireJSONRoot is a Go type that travels as JSON, inside a bytes field of a proto message. Its properties, and those
// of every named type they reach, are items of the surface.
type WireJSONRoot struct {
	// Name is how the type is spelled in the items; empty is the type's own name, package and type.
	Name string
	Type reflect.Type
}

// WireJSONSources are the sources of the wire-json surfaces. A JSON field belongs to the surface that owns its
// message (JSONFields says what each holds), and its roots are read by reflection.
func WireJSONSources() []Source {
	owners, ownersErr := ProtoOwners()
	byNative := map[string][]WireJSONRoot{}
	for _, field := range JSONFields() {
		if ownersErr != nil {
			break
		}
		native := owners[string(topLevelOf(field.Field))]
		roots, err := field.FieldRoots()
		if err != nil {
			ownersErr = err
			break
		}
		for _, root := range roots {
			byNative[native] = append(byNative[native], WireJSONRoot{Type: root})
		}
	}
	var sources []Source
	for native, roots := range byNative {
		sources = append(sources, Source{Native: native, Items: func(fs.FS) ([]string, error) {
			return WireJSONItems(roots)
		}})
	}
	if ownersErr != nil {
		sources = append(sources, Source{
			Native: nativeResource, Items: func(fs.FS) ([]string, error) { return nil, ownersErr },
		})
	}
	slices.SortFunc(sources, func(a, b Source) int { return strings.Compare(a.Native, b.Native) })
	return sources
}

// topLevelOf is the full name of the top-level message that holds a field, from the full name of the field.
func topLevelOf(field string) protoreflect.FullName {
	descriptor, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(field))
	if err != nil {
		return ""
	}
	for {
		parent := descriptor.Parent()
		if _, isFile := parent.(protoreflect.FileDescriptor); isFile {
			return descriptor.FullName()
		}
		descriptor = parent
	}
}

// WireJSONItems is the items of the roots, in no particular order, one for each property that encoding/json writes:
//
//	prop:<type>.<json name>:<shape>[:optional]
//
// The tag decides the name (no tag: the field name), a field tagged "-" and an unexported field are not properties, an
// embedded struct without a tag is inline, and omitempty or omitzero makes the property optional. The shape is the kind
// of the value: a basic kind, [] and map[string] over a shape, any, or the name of a struct, which is walked in turn.
//
// A type that writes itself (a MarshalJSON method, or encoding.TextMarshaler) is not described by its tags. A type of
// the standard library that does is a leaf, custom:<type>. Any other must have declared its shape with
// jsonshape.Declare, next to its encoder, and the members of the declaration are its properties; one that has not is
// an error, so a new encoder cannot make a surface say what it does not know. A declared value that is not an object
// is the item prop:<type>.@:<kinds>. A type is walked once, so a cycle ends.
func WireJSONItems(roots []WireJSONRoot) ([]string, error) {
	walk := wireWalk{seen: map[reflect.Type]bool{}}
	for _, root := range roots {
		walk.structs(root.Name, root.Type)
	}
	if len(walk.undeclared) > 0 {
		slices.Sort(walk.undeclared)
		return nil, fmt.Errorf("these types write their own JSON and declare no shape: declare each with "+
			"jsonshape.Declare next to its encoder: %s", strings.Join(walk.undeclared, ", "))
	}
	return walk.keys, nil
}

type wireWalk struct {
	keys       []string
	seen       map[reflect.Type]bool
	undeclared []string
}

// structs walks every type that a type is, or holds in a list, a map or a pointer.
func (w *wireWalk) structs(name string, t reflect.Type) {
	for {
		if t.Kind() == reflect.Pointer {
			t = t.Elem() // A pointer does not change what is written.
			continue
		}
		if w.seen[t] {
			return
		}
		if shape, ok := jsonshape.Lookup(t); ok {
			w.seen[t] = true
			w.declared(nameOr(name, t), shape)
			return
		}
		if writesItself(t) && !standardLibrary(t) {
			w.seen[t] = true
			w.undeclared = append(w.undeclared, t.String())
			return
		}
		switch t.Kind() { //nolint:exhaustive // Only the kinds that hold other values are walked into.
		case reflect.Slice, reflect.Array, reflect.Map:
			t = t.Elem()
			continue
		case reflect.Struct:
			if !standardLibrary(t) {
				w.seen[t] = true
				w.declared(nameOr(name, t), jsonshape.Tags(t))
			}
		}
		return
	}
}

func nameOr(name string, t reflect.Type) string {
	if name != "" {
		return name
	}
	return t.String()
}

func (w *wireWalk) declared(name string, shape jsonshape.Shape) {
	if shape.Value != "" {
		kinds := shape.Value
		if shape.Elem != nil {
			kinds = "[]" + shapeOf(shape.Elem)
			w.structs("", shape.Elem)
		}
		w.keys = append(w.keys, "prop:"+name+".@:"+kinds)
		return
	}
	for _, member := range shape.Members {
		key := "prop:" + name + "." + member.Name + ":any"
		if member.Of != nil {
			key = "prop:" + name + "." + member.Name + ":" + shapeOf(member.Of)
		}
		if member.Optional {
			key += ":optional"
		}
		w.keys = append(w.keys, key)
		if member.Of != nil {
			w.structs("", member.Of)
		}
	}
}

func indirect(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

// standardLibrary is whether a type comes from the standard library, whose paths have no dot in the first element.
func standardLibrary(t reflect.Type) bool {
	if t.PkgPath() == "" {
		return t.Name() != "" // A predeclared type; a type made by reflect.StructOf has no name.
	}
	first, _, _ := strings.Cut(t.PkgPath(), "/")
	return !strings.Contains(first, ".")
}

// writesItself is whether encoding/json asks the type, or a pointer to it, for its own text.
func writesItself(t reflect.Type) bool {
	marshalers := []reflect.Type{reflect.TypeFor[json.Marshaler](), reflect.TypeFor[encoding.TextMarshaler]()}
	for _, marshaler := range marshalers {
		if t.Implements(marshaler) || reflect.PointerTo(t).Implements(marshaler) {
			return true
		}
	}
	return false
}

// shapeOf is the kind of a value as the key spells it.
func shapeOf(t reflect.Type) string {
	t = indirect(t)
	if _, declared := jsonshape.Lookup(t); declared {
		return t.String()
	}
	if writesItself(t) {
		return "custom:" + t.String()
	}
	switch t.Kind() { //nolint:exhaustive // The kinds that encoding/json writes; the rest fall to their own name.
	case reflect.Slice, reflect.Array:
		return "[]" + shapeOf(t.Elem())
	case reflect.Map:
		return "map[" + shapeOf(t.Key()) + "]" + shapeOf(t.Elem())
	case reflect.Interface:
		return "any"
	case reflect.Struct:
		return t.String()
	default:
		return t.Kind().String()
	}
}
