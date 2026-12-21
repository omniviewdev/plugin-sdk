package manifestschema

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
)

const (
	jsonNull = "null"
	keyType  = "type"
)

// Enum restricts the items of one list key to a closed set of names.
type Enum struct {
	// Struct is the type that holds the key, Key its YAML name.
	Struct reflect.Type
	Key    string
	Values []string
}

// Tolerated adds a property that the table does not know to one object: a
// retired key whose empty form the loader still reads. Schema is the JSON
// Schema of that empty form, so the schema refuses a value and accepts the
// empty form, as the loader does.
type Tolerated struct {
	Struct reflect.Type
	Key    string
	Schema string
}

// Options names the document Generate writes.
type Options struct {
	ID          string
	Title       string
	Description string
	Enums       []Enum
	Tolerated   []Tolerated
	// Defs are struct types of the table, other than its root, described
	// under $defs by their names whether or not the root refers to them.
	Defs []reflect.Type
}

// member and obj keep the keys of a JSON object in the order they are written,
// so the output is the same on every run.
type member struct {
	key   string
	value any
}

type obj []member

func (o obj) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, m := range o {
		if i > 0 {
			buf.WriteByte(',')
		}
		key, err := json.Marshal(m.key)
		if err != nil {
			return nil, err
		}
		value, err := json.Marshal(m.value)
		if err != nil {
			return nil, err
		}
		buf.Write(key)
		buf.WriteByte(':')
		buf.Write(value)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

type generator struct {
	table *Table
	enums map[reflect.Type]map[string][]string
	extra map[reflect.Type][]Tolerated
	defs  map[string]obj
	names map[reflect.Type]string
	err   error
}

// Generate writes a draft 2020-12 JSON Schema for the document the table
// describes. Every object has additionalProperties false. A key may be null,
// and a scalar may be any YAML scalar that the decoder turns into the Go type,
// so the schema never refuses a document the loader accepts. It carries no
// required key and no value rule: the loader is the authority on those.
func Generate(table *Table, opts Options) ([]byte, error) {
	g := &generator{
		table: table,
		enums: map[reflect.Type]map[string][]string{},
		extra: map[reflect.Type][]Tolerated{},
		defs:  map[string]obj{},
		names: map[reflect.Type]string{},
	}
	for _, e := range opts.Enums {
		typ := indirect(e.Struct)
		if g.enums[typ] == nil {
			g.enums[typ] = map[string][]string{}
		}
		g.enums[typ][e.Key] = e.Values
	}
	for _, t := range opts.Tolerated {
		typ := indirect(t.Struct)
		g.extra[typ] = append(g.extra[typ], t)
	}
	root := g.object(table.root, false)
	for _, typ := range opts.Defs {
		if table.structs[indirect(typ)] == nil {
			return nil, fmt.Errorf("manifestschema: %s is not a struct of the table", typ)
		}
		g.schema(typ)
	}
	if g.err != nil {
		return nil, g.err
	}
	doc := obj{
		{"$schema", "https://json-schema.org/draft/2020-12/schema"},
		{"$id", opts.ID},
		{"title", opts.Title},
		{"description", opts.Description},
	}
	doc = append(doc, root...)
	names := make([]string, 0, len(g.defs))
	for name := range g.defs {
		names = append(names, name)
	}
	slices.Sort(names)
	defs := make(obj, 0, len(names))
	for _, name := range names {
		defs = append(defs, member{name, g.defs[name]})
	}
	doc = append(doc, member{"$defs", defs})
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err = json.Indent(&out, raw, "", "  "); err != nil {
		return nil, err
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

// object describes a struct as an object schema.
func (g *generator) object(typ reflect.Type, nullable bool) obj {
	props := obj{}
	for _, f := range g.table.Fields(typ) {
		schema := g.schema(f.Type)
		if values, ok := g.enums[typ][f.Key]; ok {
			schema = obj{
				{keyType, []string{"array", jsonNull}},
				{"items", obj{{"enum", values}}},
			}
		}
		props = append(props, member{f.Key, schema})
	}
	for _, t := range g.extra[typ] {
		if !json.Valid([]byte(t.Schema)) {
			g.err = fmt.Errorf("manifestschema: tolerated key %q has an invalid schema", t.Key)
			continue
		}
		props = append(props, member{t.Key, json.RawMessage(t.Schema)})
	}
	var kind any = "object"
	if nullable {
		kind = []string{"object", jsonNull}
	}
	return obj{
		{keyType, kind},
		{"properties", props},
		{"additionalProperties", false},
	}
}

func (g *generator) schema(typ reflect.Type) any {
	typ = indirect(typ)
	switch typ.Kind() { //nolint:exhaustive // the manifest holds no other kinds
	case reflect.Struct:
		name, ok := g.names[typ]
		if !ok {
			name = typ.Name()
			for other, taken := range g.names {
				if taken == name && other != typ {
					g.err = fmt.Errorf("manifestschema: %s and %s share the name %s", other, typ, name)
				}
			}
			g.names[typ] = name
			g.defs[name] = nil // reserve the name before the type is described
			g.defs[name] = g.object(typ, true)
		}
		return obj{{"$ref", "#/$defs/" + name}}
	case reflect.Slice, reflect.Array:
		return obj{{keyType, []string{"array", jsonNull}}, {"items", g.schema(typ.Elem())}}
	case reflect.Map:
		return obj{{keyType, []string{"object", jsonNull}}, {"additionalProperties", g.schema(typ.Elem())}}
	case reflect.String:
		return obj{{keyType, []string{"string", "number", "boolean", jsonNull}}}
	case reflect.Bool:
		return obj{{keyType, []string{"boolean", "string", jsonNull}}}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return obj{{keyType, []string{"number", jsonNull}}}
	default:
		g.err = fmt.Errorf("manifestschema: no schema for %s", typ)
		return true
	}
}
