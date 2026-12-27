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
	"slices"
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

// NewTable derives the table of root and every struct type below it, and of
// each of more: Check walks a document from root, and Generate can describe
// the others under $defs (Options.Defs). A yaml tag that the table cannot
// represent (inline, a duplicate key) is a mistake in the manifest types and
// panics, so a test catches it at once.
func NewTable(root reflect.Type, more ...reflect.Type) *Table {
	t := &Table{root: indirect(root), structs: map[reflect.Type]*object{}}
	t.add(t.root)
	for _, typ := range more {
		t.add(typ)
	}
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

// ErrUnknownKey is wrapped by the error Check returns for a key not in the table.
var ErrUnknownKey = errors.New("unknown key")

// ErrTooComplex marks a document that exceeds a structural limit.
var ErrTooComplex = errors.New("document is too complex")

// NodeError is the error Check returns. Its text holds only the line and
// sanitized keys and indices; Line lets a caller that walks a part of a larger
// file report the line in that file.
type NodeError struct {
	// Line is the 1-based line of the node in the document Check walked.
	Line int
	// Reason is what is wrong with the node, in a sentence that holds nothing of the document. It is empty for an
	// unknown key, whose sentence is the text of the error.
	Reason string
	// Pointer is the place of the node as an RFC 6901 pointer. Its keys are the document's own words: a caller that
	// must not quote the document replaces those it does not know.
	Pointer string
	text    string
	kind    error
}

func (e *NodeError) Error() string { return e.text }

// Unwrap returns ErrUnknownKey, ErrTooComplex or nil.
func (e *NodeError) Unwrap() error { return e.kind }

const (
	maxNodes = 1 << 16 // Includes the root and mapping keys.
	maxDepth = 32      // Root is level one.
	// yaml.v3 compares all pairs of keys even after our linear duplicate check.
	// Bound that work for open maps and for containers in the wrong field.
	maxMappingKeys = 128
	maxKeyBytes    = 64
)

type step struct {
	key   string
	index int
}

type walker struct {
	table    *Table
	tolerate func(key string, value *yaml.Node) bool
	nodes    int
	path     []step
	// noTags refuses every explicit tag, also one that only repeats what the parser would infer (CheckPlain).
	noTags bool
	// prune removes unknown keys and lists them in pruned (Prune).
	prune  bool
	pruned []string
}

// Check walks the entire tree, including types with their own UnmarshalYAML.
// On failure it returns the enclosing top-level key (if any) for classification
// and a *NodeError: a diagnostic that contains only the line and sanitized
// keys and indices.
func (t *Table) Check(node *yaml.Node) (string, error) {
	return t.CheckTolerating(node, nil)
}

// CheckTolerating is Check with one exception: a top-level key that the table
// does not know is skipped when tolerate reports its value as one the caller
// reads and ignores. The key still counts for duplicates. tolerate must refuse
// any alias, anchor or tag in the value itself, because the walk does not
// visit a skipped value.
func (t *Table) CheckTolerating(node *yaml.Node, tolerate func(key string, value *yaml.Node) bool) (string, error) {
	w := walker{table: t, tolerate: tolerate}
	err := w.value(node, t.root)
	if len(w.path) != 0 {
		return w.path[0].key, err
	}
	return "", err
}

// CheckPlain is Check for a format that has no explicit tag at all: a tag of the core schema is refused too.
func (t *Table) CheckPlain(node *yaml.Node) error {
	w := walker{table: t, noTags: true}
	return w.value(node, t.root)
}

// Prune is CheckTolerating for a reader that runs on: a key that the table does not know, at any depth, is walked as
// any value is, removed from node with its value and answered by its key path, instead of refused.
func (t *Table) Prune(node *yaml.Node, tolerate func(key string, value *yaml.Node) bool) ([]string, string, error) {
	w := walker{table: t, tolerate: tolerate, prune: true}
	err := w.value(node, t.root)
	if len(w.path) != 0 {
		return w.pruned, w.path[0].key, err
	}
	return w.pruned, "", err
}

// visit never follows an alias, even to determine its tag. Invalid keys are
// reported at their enclosing mapping, before using their text in a path.
func (w *walker) visit(node *yaml.Node, key bool) error {
	w.nodes++
	depth := len(w.path) + 1
	if key {
		depth++ // The key has not been admitted to the path yet.
	}
	switch {
	case w.nodes > maxNodes:
		return w.limit(node, "node")
	case depth > maxDepth:
		return w.limit(node, "depth")
	case node.Kind == yaml.AliasNode:
		return w.reject(node, "YAML aliases are not allowed")
	case node.Anchor != "":
		return w.reject(node, "YAML anchors are not allowed")
	case key && (node.Value == "<<" || node.Tag == "!!merge"):
		return w.reject(node, "YAML merge keys are not allowed")
	case node.Style&yaml.TaggedStyle != 0:
		// Accept only a redundant core tag. In particular a !!null mapping
		// would otherwise bypass yaml.v3's UnmarshalYAML dispatch.
		implicit := yaml.Node{Kind: node.Kind, Style: node.Style, Value: node.Value}
		if w.noTags || node.Tag == "!!merge" || node.Tag != implicit.ShortTag() {
			return w.reject(node, "unsupported YAML tag")
		}
	}
	return nil
}

// Follow the actual node kind even where it disagrees with the field type.
// A malformed value must not hide aliases, duplicate keys or excessive nesting.
func (w *walker) value(node *yaml.Node, typ reflect.Type) error {
	if err := w.visit(node, false); err != nil {
		return err
	}
	if len(w.path) == 0 && node.Kind != yaml.MappingNode {
		return w.reject(node, "plugin manifest must be a mapping")
	}
	if typ != nil {
		typ = indirect(typ)
	}
	switch node.Kind { //nolint:exhaustive // Only containers have children.
	case yaml.MappingNode:
		return w.mapping(node, typ)
	case yaml.SequenceNode:
		var elem reflect.Type
		if typ != nil && (typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array) {
			elem = typ.Elem()
		}
		for i, item := range node.Content {
			w.path = append(w.path, step{index: i})
			if err := w.value(item, elem); err != nil {
				return err
			}
			w.path = w.path[:len(w.path)-1]
		}
	default:
	}
	return nil
}

func (w *walker) mapping(node *yaml.Node, typ reflect.Type) error {
	const pairSize = 2
	count := len(node.Content) / pairSize
	if count > maxMappingKeys {
		return w.limit(node, "mapping")
	}
	obj := w.table.structs[typ]
	var field reflect.Type
	if typ != nil && typ.Kind() == reflect.Map {
		field = typ.Elem()
	}
	seen := make(map[string]struct{}, count)
	for i := 0; i < len(node.Content); i += pairSize {
		key := node.Content[i]
		if err := w.visit(key, true); err != nil {
			return err
		}
		if key.Kind != yaml.ScalarNode || key.Tag != "!!str" {
			return w.reject(key, "mapping keys must be strings")
		}
		w.path = append(w.path, step{key: key.Value, index: -1})
		if _, duplicate := seen[key.Value]; duplicate {
			return w.reject(key, "duplicate key")
		}
		seen[key.Value] = struct{}{}
		if obj != nil {
			field = obj.byKey[key.Value]
			if field == nil && len(w.path) == 1 && w.tolerate != nil && w.tolerate(key.Value, node.Content[i+1]) {
				w.path = w.path[:len(w.path)-1]
				continue
			}
			if field == nil && w.prune {
				if err := w.value(node.Content[i+1], nil); err != nil {
					return err
				}
				w.pruned = append(w.pruned, w.location())
				w.path = w.path[:len(w.path)-1]
				node.Content = slices.Delete(node.Content, i, i+pairSize)
				i -= pairSize
				continue
			}
			if field == nil {
				return &NodeError{
					Line: key.Line,
					text: fmt.Sprintf(`line %d: %v "%s" (at %s)`, key.Line, ErrUnknownKey, segment(key.Value), w.location()),
					kind: ErrUnknownKey,
				}
			}
		}
		value, pruned := node.Content[i+1], len(w.pruned)
		if err := w.value(value, field); err != nil {
			return err
		}
		w.path = w.path[:len(w.path)-1]
		// A block that pruning emptied goes with its keys: an empty one can be refused where an absent one is not.
		if len(w.pruned) > pruned && value.Kind == yaml.MappingNode && len(value.Content) == 0 {
			node.Content = slices.Delete(node.Content, i, i+pairSize)
			i -= pairSize
		}
	}
	return nil
}

func (w *walker) reject(node *yaml.Node, reason string) error {
	return &NodeError{
		Line: node.Line, Reason: reason, Pointer: w.pointer(),
		text: fmt.Sprintf("line %d: %s (at %s)", node.Line, reason, w.location()),
	}
}

func (w *walker) limit(node *yaml.Node, kind string) error {
	reason := fmt.Sprintf("%v: %s limit exceeded", ErrTooComplex, kind)
	return &NodeError{
		Line: node.Line, Reason: reason, Pointer: w.pointer(),
		text: fmt.Sprintf("line %d: %s (at %s)", node.Line, reason, w.location()),
		kind: ErrTooComplex,
	}
}

// pointer is the path of the walk as an RFC 6901 pointer.
func (w *walker) pointer() string {
	var out strings.Builder
	for _, s := range w.path {
		out.WriteByte('/')
		if s.index >= 0 {
			out.WriteString(strconv.Itoa(s.index))
			continue
		}
		out.WriteString(strings.ReplaceAll(strings.ReplaceAll(s.key, "~", "~0"), "/", "~1"))
	}
	return out.String()
}

func (w *walker) location() string {
	if len(w.path) == 0 {
		return "$"
	}
	var path strings.Builder
	for _, s := range w.path {
		if s.index >= 0 {
			path.WriteByte('[')
			path.WriteString(strconv.Itoa(s.index))
			path.WriteByte(']')
			continue
		}
		if path.Len() != 0 {
			path.WriteByte('.')
		}
		if s.key == "" {
			path.WriteString(`""`)
		} else {
			path.WriteString(segment(s.key))
		}
	}
	return path.String()
}

// segment bounds rendered bytes, not just input bytes. Escape path punctuation,
// controls and non-ASCII bytes so a key cannot forge a path or another log line.
func segment(key string) string {
	const hex = "0123456789abcdef"
	var out strings.Builder
	for i := range len(key) {
		b := key[i]
		escape := b < ' ' || b > '~' || strings.IndexByte(`."[]\()`, b) >= 0
		if out.Len() == maxKeyBytes || (escape && out.Len()+len(`\x00`) > maxKeyBytes) {
			out.WriteString("…")
			break
		}
		if escape {
			out.WriteString(`\x`)
			out.WriteByte(hex[b>>4])
			out.WriteByte(hex[b&0xf])
		} else {
			out.WriteByte(b)
		}
	}
	return out.String()
}
