// Package manifestschema holds the one key table of plugin.yaml.
//
// The table is derived by reflection from the yaml struct tags of the manifest
// types. The strict decode of pkg/config walks a document against it, and
// Generate writes schema/plugin/v1.json from it, so the loader and the schema
// cannot name different keys.
package manifestschema

import (
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Field is one key of a manifest object.
type Field struct {
	// Key is the name the key has in YAML.
	Key string
	// Type is the Go type of the value.
	Type reflect.Type
}

type object struct {
	fields []Field
	byKey  map[string]reflect.Type
}

// Table is the key set of every struct reachable from a root type.
type Table struct {
	root    reflect.Type
	structs map[reflect.Type]*object
}

// NewTable derives the table of root and every struct type below it. A yaml
// tag that the table cannot represent (inline, a duplicate key) is a mistake
// in the manifest types and panics, so a test catches it at once.
func NewTable(root reflect.Type) *Table {
	t := &Table{root: indirect(root), structs: map[reflect.Type]*object{}}
	t.add(t.root)
	return t
}

func indirect(typ reflect.Type) reflect.Type {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	return typ
}

func (t *Table) add(typ reflect.Type) {
	typ = indirect(typ)
	switch typ.Kind() { //nolint:exhaustive // only containers and structs hold keys
	case reflect.Slice, reflect.Array, reflect.Map:
		t.add(typ.Elem())
	case reflect.Struct:
		if _, done := t.structs[typ]; done {
			return
		}
		obj := &object{byKey: map[string]reflect.Type{}}
		t.structs[typ] = obj
		for i := range typ.NumField() {
			sf := typ.Field(i)
			if !sf.IsExported() {
				continue
			}
			key, skip := fieldKey(sf)
			if skip {
				continue
			}
			if _, dup := obj.byKey[key]; dup {
				panic(fmt.Sprintf("manifestschema: %s has key %q twice", typ, key))
			}
			obj.byKey[key] = sf.Type
			obj.fields = append(obj.fields, Field{Key: key, Type: sf.Type})
			t.add(sf.Type)
		}
	default:
	}
}

// fieldKey applies yaml.v3's naming: the tag name, or the lower-cased Go name.
func fieldKey(sf reflect.StructField) (string, bool) {
	tag := sf.Tag.Get("yaml")
	if tag == "-" {
		return "", true
	}
	name, flags, _ := strings.Cut(tag, ",")
	for flag := range strings.SplitSeq(flags, ",") {
		if flag == "inline" {
			panic(fmt.Sprintf("manifestschema: field %s is inline, which the table does not support", sf.Name))
		}
	}
	if name == "" {
		name = strings.ToLower(sf.Name)
	}
	return name, false
}

// Fields lists the keys of a struct type in declaration order.
func (t *Table) Fields(typ reflect.Type) []Field {
	if obj := t.structs[indirect(typ)]; obj != nil {
		return obj.fields
	}
	return nil
}

// Structs lists every struct type of the table, the root first, in the order
// the walk met them.
func (t *Table) Structs() []reflect.Type {
	out := make([]reflect.Type, 0, len(t.structs))
	seen := map[reflect.Type]bool{}
	var visit func(reflect.Type)
	visit = func(typ reflect.Type) {
		typ = indirect(typ)
		switch typ.Kind() { //nolint:exhaustive // only containers and structs hold keys
		case reflect.Slice, reflect.Array, reflect.Map:
			visit(typ.Elem())
		case reflect.Struct:
			if seen[typ] {
				return
			}
			seen[typ] = true
			out = append(out, typ)
			for _, f := range t.structs[typ].fields {
				visit(f.Type)
			}
		default:
		}
	}
	visit(t.root)
	return out
}

// Trusted reports whether a struct type decodes itself. The walk does not look
// inside such a type; its decoder is the one that refuses an unknown key.
func Trusted(typ reflect.Type) bool {
	typ = indirect(typ)
	return typ.Kind() == reflect.Struct && reflect.PointerTo(typ).Implements(reflect.TypeFor[yaml.Unmarshaler]())
}

// ErrUnknownKey is wrapped by the error Check returns for a key not in the table.
var ErrUnknownKey = errors.New("unknown key")

// ErrTooComplex is returned when a document expands past the walk's budget.
var ErrTooComplex = errors.New("document is too complex")

// maxVisits bounds the nodes the walk visits, counting each use of an alias.
const maxVisits = 1 << 16

type step struct {
	key   string
	index int
}

type walker struct {
	table  *Table
	budget int
	path   []step
}

// Check walks a decoded YAML node against the table and returns an error
// wrapping ErrUnknownKey for the first key that is not in it. The error names
// the key, its path and its line, never a value. Aliases and merge keys are
// resolved before the check. A struct type that decodes itself is not walked,
// except the root, which is the type being decoded.
func (t *Table) Check(node *yaml.Node) error {
	w := walker{table: t, budget: maxVisits}
	return w.value(node, t.root, true)
}

func (w *walker) value(node *yaml.Node, typ reflect.Type, root bool) error {
	if w.budget--; w.budget < 0 {
		return ErrTooComplex
	}
	node = resolve(node)
	typ = indirect(typ)
	switch typ.Kind() { //nolint:exhaustive // scalars carry no keys
	case reflect.Struct:
		if node.Kind != yaml.MappingNode || (!root && Trusted(typ)) {
			return nil
		}
		return w.mapping(node, typ)
	case reflect.Slice, reflect.Array:
		if node.Kind != yaml.SequenceNode {
			return nil
		}
		for i, item := range node.Content {
			w.path = append(w.path, step{index: i})
			if err := w.value(item, typ.Elem(), false); err != nil {
				return err
			}
			w.path = w.path[:len(w.path)-1]
		}
	case reflect.Map:
		if node.Kind != yaml.MappingNode {
			return nil
		}
		return w.pairs(node, func(key, val *yaml.Node) error {
			w.path = append(w.path, step{key: key.Value, index: -1})
			if err := w.value(val, typ.Elem(), false); err != nil {
				return err
			}
			w.path = w.path[:len(w.path)-1]
			return nil
		})
	default:
	}
	return nil
}

func (w *walker) mapping(node *yaml.Node, typ reflect.Type) error {
	obj := w.table.structs[typ]
	return w.pairs(node, func(key, val *yaml.Node) error {
		fieldType, ok := obj.byKey[key.Value]
		if !ok {
			return w.unknown(key)
		}
		w.path = append(w.path, step{key: key.Value, index: -1})
		if err := w.value(val, fieldType, false); err != nil {
			return err
		}
		w.path = w.path[:len(w.path)-1]
		return nil
	})
}

// pairs visits the key and value of a mapping, following merge keys so that a
// merged key is checked like a written one.
func (w *walker) pairs(node *yaml.Node, visit func(key, val *yaml.Node) error) error {
	if w.budget--; w.budget < 0 {
		return ErrTooComplex
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, val := resolve(node.Content[i]), node.Content[i+1]
		if key.Kind != yaml.ScalarNode || key.Tag != "!!merge" {
			if err := visit(key, val); err != nil {
				return err
			}
			continue
		}
		for _, source := range mergeSources(val) {
			if err := w.pairs(source, visit); err != nil {
				return err
			}
		}
	}
	return nil
}

func resolve(node *yaml.Node) *yaml.Node {
	for node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	return node
}

// mergeSources lists the mappings a merge key's value names: one mapping, or
// each mapping of a sequence.
func mergeSources(val *yaml.Node) []*yaml.Node {
	val = resolve(val)
	switch val.Kind { //nolint:exhaustive // only mappings merge
	case yaml.MappingNode:
		return []*yaml.Node{val}
	case yaml.SequenceNode:
		var sources []*yaml.Node
		for _, item := range val.Content {
			if item = resolve(item); item.Kind == yaml.MappingNode {
				sources = append(sources, item)
			}
		}
		return sources
	default:
		return nil
	}
}

func (w *walker) unknown(key *yaml.Node) error {
	var path strings.Builder
	for _, s := range w.path {
		if s.index >= 0 {
			path.WriteByte('[')
			path.WriteString(strconv.Itoa(s.index))
			path.WriteByte(']')
			continue
		}
		if path.Len() > 0 {
			path.WriteByte('.')
		}
		path.WriteString(s.key)
	}
	if path.Len() > 0 {
		path.WriteByte('.')
	}
	path.WriteString(key.Value)
	return fmt.Errorf("line %d: %w %q (at %s)", key.Line, ErrUnknownKey, key.Value, path.String())
}
