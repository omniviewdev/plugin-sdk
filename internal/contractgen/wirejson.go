package contractgen

import (
	"encoding"
	"encoding/json"
	"io/fs"
	"reflect"
	"slices"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/link"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/metric"
)

// WireJSONRoot is a Go type that travels as JSON, inside a bytes field of a proto message. Its properties, and those
// of every named type they reach, are items of the surface.
type WireJSONRoot struct {
	// Name is how the type is spelled in the items; empty is the type's own name, package and type.
	Name string
	Type reflect.Type
}

// wireJSONRoots says which Go types travel as JSON, by the Native of the surface whose wire carries them. Each is the
// type that a *_json field of the proto, or the payload of an activity, holds: the address and scope formats, the
// connection and its status, the connection metadata events, the action descriptor, preview and affected frame, the
// activity presentation, the relationship extractor, and the finite-metric request and catalog types. The properties
// are read from the types, so a field added to one of them is an item without an edit here; a new root is an edit.
//
//nolint:gochecknoglobals // A table, read-only.
var wireJSONRoots = map[string][]WireJSONRoot{
	nativeResource: {
		{Type: reflect.TypeFor[resourcev2.ResourceAddress]()},
		{Type: reflect.TypeFor[resourcev2.ResourceReference]()},
		{Type: reflect.TypeFor[resourcev2.ScopeEntry]()},
		{Type: reflect.TypeFor[resourcev2.ScopeConstraint]()},
		{Type: reflect.TypeFor[resourcev2.QueryScope]()},
		{Type: reflect.TypeFor[resourcev2.AccessRoute]()},
		{Type: reflect.TypeFor[resourcev2.ConnectionMetadataSnapshot]()},
		{Type: reflect.TypeFor[resourcev2.ConnectionMetadataUpdate]()},
		{Type: reflect.TypeFor[resourcev2.ConnectionMetadataEvent]()},
		{Type: reflect.TypeFor[resourcev2.ActivityPresentation]()},
		{Type: reflect.TypeFor[action.Descriptor]()},
		{Type: reflect.TypeFor[action.Preview]()},
		{Type: reflect.TypeFor[action.AffectedFrame]()},
		{Type: reflect.TypeFor[link.Extractor]()},
		{Type: reflect.TypeFor[types.Connection]()},
		{Type: reflect.TypeFor[types.ConnectionStatus]()},
	},
	nativeMetricFinite: {
		{Type: reflect.TypeFor[metric.FiniteMetricDescriptor]()},
		{Type: reflect.TypeFor[metric.ResourceMetricsQuery]()},
		{Type: reflect.TypeFor[metric.ResourceMetricsResponse]()},
		{Type: reflect.TypeFor[metric.ResourceMetricsCatalog]()},
		{Type: reflect.TypeFor[metric.ResourceMetricsCatalogRequest]()},
		{Type: reflect.TypeFor[metric.MetricOwnerCatalog]()},
	},
}

// WireJSONSources are the sources of the wire-json surfaces: each reads the roots of its row by reflection.
func WireJSONSources() []Source {
	var sources []Source
	for native, roots := range wireJSONRoots {
		sources = append(sources, Source{Native: native, Items: func(fs.FS) ([]string, error) {
			return WireJSONItems(roots), nil
		}})
	}
	slices.SortFunc(sources, func(a, b Source) int { return strings.Compare(a.Native, b.Native) })
	return sources
}

// WireJSONItems is the items of the roots, in no particular order, one for each property that encoding/json writes:
//
//	prop:<type>.<json name>:<shape>[:optional]
//
// The tag decides the name (no tag: the field name), a field tagged "-" and an unexported field are not properties, an
// embedded struct without a tag is inline, and omitempty or omitzero makes the property optional. The shape is the kind
// of the value: a basic kind, [] and map[string] over a shape, any, the name of a struct that is walked in turn, or
// custom:<type> for a type that writes itself (json.Marshaler or encoding.TextMarshaler), whose tags then say nothing
// of the wire. Pointers are not a shape: a nil pointer is what omitempty omits.
func WireJSONItems(roots []WireJSONRoot) []string {
	walk := wireWalk{seen: map[reflect.Type]bool{}}
	for _, root := range roots {
		walk.structs(root.Name, root.Type)
	}
	return walk.keys
}

type wireWalk struct {
	keys []string
	seen map[reflect.Type]bool
}

// structs walks every struct that a type is, or holds in a list, a map or a pointer.
func (w *wireWalk) structs(name string, t reflect.Type) {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || w.seen[t] {
		return
	}
	w.seen[t] = true
	if name == "" {
		name = t.String()
	}
	w.fields(name, t)
}

func (w *wireWalk) fields(owner string, t reflect.Type) {
	for i := range t.NumField() {
		field := t.Field(i)
		tag, hasTag := field.Tag.Lookup("json")
		jsonName, options, _ := strings.Cut(tag, ",")
		switch {
		case tag == "-":
			continue
		case field.Anonymous && jsonName == "" && embeddedStruct(field.Type):
			w.fields(owner, indirect(field.Type))
			continue
		case !field.IsExported():
			continue
		}
		if !hasTag || jsonName == "" {
			jsonName = field.Name
		}
		key := "prop:" + owner + "." + jsonName + ":" + shape(field.Type)
		flags := strings.Split(options, ",")
		if slices.Contains(flags, "omitempty") || slices.Contains(flags, "omitzero") {
			key += ":optional"
		}
		w.keys = append(w.keys, key)
		if !writesItself(field.Type) {
			w.structs("", field.Type)
		}
	}
}

func indirect(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

func embeddedStruct(t reflect.Type) bool { return indirect(t).Kind() == reflect.Struct }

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

// shape is the kind of a value as the key spells it.
func shape(t reflect.Type) string {
	t = indirect(t)
	if writesItself(t) {
		return "custom:" + t.String()
	}
	switch t.Kind() { //nolint:exhaustive // The kinds that encoding/json writes; the rest fall to their own name.
	case reflect.Slice, reflect.Array:
		return "[]" + shape(t.Elem())
	case reflect.Map:
		return "map[" + shape(t.Key()) + "]" + shape(t.Elem())
	case reflect.Interface:
		return "any"
	case reflect.Struct:
		return t.String()
	default:
		return t.Kind().String()
	}
}
