package credential

import (
	"context"
	"fmt"

	"google.golang.org/protobuf/encoding/protowire"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// fields is the effective schema, including inherited constraints and presentation, and groups
// the effective groups of the type, declared or inherited. Canonical schemas have neither a
// plugin-owned declaration nor an author callback.
type materialSchema struct {
	declaration *pb.Type
	base        *materialSchema
	fields      []Field
	groups      []FieldGroup
}

type schemaResolver struct {
	manager  *Manager
	indices  map[string]int
	visiting []bool
}

func (m *Manager) compileSchemas() error {
	r := schemaResolver{manager: m, indices: make(map[string]int, len(m.types)), visiting: make([]bool, len(m.types))}
	types := m.inventory.GetTypes()
	for i, d := range types {
		r.indices[d.GetId()] = i
	}
	for i := range types {
		if _, err := r.resolve(i); err != nil {
			return err
		}
	}
	for i, d := range m.inventory.GetIssuers() {
		if r.core(d.GetProduces()) == nil {
			return fmt.Errorf("issuers[%d].produces: type is neither canonical nor declared by this plugin", i)
		}
	}
	return nil
}

// Cache only while building the registry. Lookups during dispatch never mutate it.
func (r *schemaResolver) core(id string) *materialSchema {
	if s := r.manager.schemas[id]; s != nil {
		return s
	}
	fields, ok := canonicalFields(id)
	if !ok {
		return nil
	}
	s := &materialSchema{fields: fields}
	r.manager.schemas[id] = s
	return s
}

func (r *schemaResolver) resolve(i int) (*materialSchema, error) {
	d := r.manager.inventory.GetTypes()[i]
	typeID := d.GetId()
	if s := r.manager.schemas[typeID]; s != nil {
		return s, nil
	}
	if r.visiting[i] {
		return nil, fmt.Errorf("types[%d].extends: inheritance cycle", i)
	}
	r.visiting[i] = true
	own := r.manager.types[typeID]
	fields, groups := own.Fields, own.Groups
	var base *materialSchema
	if baseID := d.GetExtends(); baseID != "" {
		var err error
		base, err = r.resolveBase(i, baseID)
		if err != nil {
			return nil, err
		}
		fields, err = mergeFields(base.fields, fields)
		if err == nil {
			groups, err = mergeGroups(base.groups, groups)
		}
		if err != nil {
			return nil, fmt.Errorf("types[%d].%w", i, err)
		}
	}
	if err := checkGroupReferences(own.Fields, groups); err != nil {
		return nil, fmt.Errorf("types[%d].%w", i, err)
	}
	s := &materialSchema{declaration: d, base: base, fields: fields, groups: groups}
	r.manager.schemas[typeID] = s
	r.visiting[i] = false
	return s, nil
}

func (r *schemaResolver) resolveBase(i int, id string) (*materialSchema, error) {
	if j, local := r.indices[id]; local {
		return r.resolve(j)
	}
	if base := r.core(id); base != nil {
		return base, nil
	}
	return nil, fmt.Errorf("types[%d].extends: base is neither canonical nor declared by this plugin", i)
}

// A subtype may add a field or tighten a declaration. Repeating an inherited
// field cannot remove its secret/required flags or substitute another format.
// An omitted format inherits; multiline is only a presentation hint. So is the
// rest of the presentation: the repeated field inherits each member it leaves
// empty, and one it states replaces the base's. The result must still agree with itself.
func mergeFields(base, own []Field) ([]Field, error) {
	if len(base) == 0 {
		return own, nil
	}
	if len(own) == 0 {
		return base, nil
	}
	index := make(map[string]int, len(base))
	for i, f := range base {
		index[f.Name] = i
	}
	out := make([]Field, len(base), min(cw.MaxMaterialFields, len(base)+len(own)))
	copy(out, base)
	for i, f := range own {
		j, inherited := index[f.Name]
		if !inherited {
			if len(out) >= cw.MaxMaterialFields {
				return nil, fmt.Errorf("fields[%d]: effective schema exceeds field limit", i)
			}
			out = append(out, f)
			continue
		}
		old := base[j]
		switch {
		case old.Secret && !f.Secret:
			return nil, fmt.Errorf("fields[%d].secret: weakens an inherited secret field", i)
		case old.Required && !f.Required:
			return nil, fmt.Errorf("fields[%d].required: weakens an inherited required field", i)
		case old.Format != "" && f.Format != "" && old.Format != f.Format:
			return nil, fmt.Errorf("fields[%d].format: conflicts with inherited format", i)
		}
		if f.Format == "" {
			f.Format = old.Format
		}
		f.Multiline = f.Multiline || old.Multiline
		f = inheritPresentation(f, old)
		if err := checkFieldCoherence(f); err != nil {
			return nil, fmt.Errorf("fields[%d].%w", i, err)
		}
		out[j] = f
	}
	return out, nil
}

// fieldsOf returns the effective fields of a type this plugin declares or of a canonical type.
func (m *Manager) fieldsOf(id string) ([]Field, bool) {
	if s := m.schemas[id]; s != nil {
		return s.fields, true
	}
	return canonicalFields(id)
}

// checkMaterial enforces field presence, absence of extras, and byte budgets
// without rendering or copying values. The transport separately admits the
// complete outer frame (e.g. an import containing several materials).
func (m *Manager) checkMaterial(id string, material Material) error {
	if len(id) > cw.MaxTypeIDBytes || len(material) > cw.MaxMaterialFields {
		return ErrInvalidMaterial
	}
	// An importer may return canonical drafts even if no issuer named that type.
	// Never treat an unknown non-core type as an opaque schema.
	fields, ok := m.fieldsOf(id)
	if !ok {
		return ErrInvalidMaterial
	}
	found, encoded := 0, 0
	for _, f := range fields {
		v, present := material[f.Name]
		if f.Required && len(v) == 0 || len(v) > cw.MaxMaterialBytes {
			return ErrInvalidMaterial
		}
		if present {
			found++
			// fields=1 is a map entry containing key=1 and value=2, even
			// when the value is empty. Bound the exact framed material size.
			const keyTag, valueTag = 1, 2
			entry := protowire.SizeTag(keyTag) + protowire.SizeBytes(len(f.Name))
			entry += protowire.SizeTag(valueTag) + protowire.SizeBytes(len(v))
			encoded += protowire.SizeTag(1) + protowire.SizeBytes(entry)
		}
	}
	if found != len(material) || encoded > cw.MaxFrameBytes {
		return ErrInvalidMaterial
	}
	return nil
}

// validate runs every local validator base-first after the structural check.
// It is private to server dispatch, whose error boundary discards native text.
func (m *Manager) validate(ctx context.Context, id string, material Material) error {
	if err := m.checkMaterial(id, material); err != nil {
		return err
	}
	s := m.schemas[id]
	if s == nil || s.declaration == nil {
		return nil // A canonical type has only the SDK schema check.
	}
	return m.validateLevel(ctx, material, s, s)
}

func (m *Manager) validateLevel(ctx context.Context, material Material, s, leaf *materialSchema) error {
	if s.base != nil && s.base.declaration != nil {
		if err := m.validateLevel(ctx, material, s.base, leaf); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	validate := m.types[s.declaration.GetId()].Validate
	if validate == nil {
		return ErrInvalidMaterial // A host-side inventory cannot validate as the author.
	}
	if s != leaf {
		// Parent code receives neither subtype-only fields nor mutable aliases
		// into the next validator's input. A parent may even wipe its projection.
		projected := make(Material, len(s.fields))
		n := 0
		for _, f := range s.fields {
			if v, present := material[f.Name]; present {
				projected[f.Name] = v
				n += len(v)
			}
		}
		// Keep the backing store separate from the callback-owned map: cleanup
		// cannot miss a deleted entry or wipe a value supplied by the callback.
		store := make([]byte, n)
		defer clear(store)
		off := 0
		for name, v := range projected {
			end := off + copy(store[off:], v)
			projected[name] = store[off:end:end]
			off = end
		}
		material = projected
	}
	// An earlier validator may have retired the bind. Check each native
	// entry, after building its projection, without holding the generation.
	if err := checkProtectedDispatch(ctx); err != nil {
		return err
	}
	return validate(ctx, material)
}
