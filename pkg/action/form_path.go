package action

import (
	"errors"
	"slices"
)

// MaxFormPathBytes bounds a property's Path.
const MaxFormPathBytes = 256

// formPath admits a property's Path: a JSON Pointer (RFC 6901) to a value below the root of an object, on a property
// whose value is one scalar.
func (b *schemaBudget) formPath(p SchemaProperty, depth int) error {
	if p.Path == "" {
		return nil
	}
	switch p.Type {
	case SchemaString, SchemaInteger, SchemaNumber, SchemaBoolean:
	case SchemaObject, SchemaArray:
		return errors.New("only a string, number, integer or boolean property names a path")
	default:
		return errors.New("only a string, number, integer or boolean property names a path")
	}
	// A default is what a run is given for a parameter that is not sent, and one with a path that is left alone is not
	// sent: the run would write the default over the value that the person saw standing.
	if p.Default != nil {
		return errors.New("a property that names a path has no default")
	}
	if len(p.Path) > MaxFormPathBytes || len(p.Path) < 2 || p.Path[0] != '/' || !plainPreviewText(p.Path) {
		return errors.New("schema path must be a JSON Pointer below the root, in plain text")
	}
	for i := range len(p.Path) {
		if p.Path[i] == '~' && (i+1 == len(p.Path) || p.Path[i+1] != '0' && p.Path[i+1] != '1') {
			return errors.New("schema path must be a JSON Pointer below the root, in plain text")
		}
	}
	if err := b.add(depth, 1, len(`,"path":`)); err != nil {
		return err
	}
	return b.quoted(depth, p.Path)
}

// validateFormPaths holds paths to where they mean something: the fields of the form of an action that accepts chosen
// objects, whose values the host reads from them. A path anywhere else says nothing a host can do.
func validateFormPaths(d *Descriptor) error {
	elsewhere := errors.New("only a parameter of an action that accepts objects, and none within one, names a path")
	for _, s := range []*Schema{d.OutputSchema, d.ProgressSchema} {
		if s != nil && s.HasFormPaths() {
			return elsewhere
		}
	}
	if d.ParamsSchema == nil {
		return nil
	}
	for name, p := range d.ParamsSchema.Properties {
		if p.Path != "" && d.Accepts == nil {
			return elsewhere
		}
		// A required parameter is sent also when nobody touched it, with what stood when the form opened: the run would
		// write that back over what stands by then.
		if p.Path != "" && slices.Contains(d.ParamsSchema.Required, name) {
			return errors.New("a required parameter names no path")
		}
		p.Path = ""
		if p.HasFormPaths() {
			return elsewhere
		}
	}
	return nil
}

// HasFormPaths reports whether any property names a Path.
func (s Schema) HasFormPaths() bool { return anyFormPath(s.Properties) }

// HasFormPaths reports whether the property, or one within it, names a Path.
func (p SchemaProperty) HasFormPaths() bool { return anyFormPath(map[string]SchemaProperty{"": p}) }

func anyFormPath(properties map[string]SchemaProperty) bool {
	for _, p := range properties {
		if p.Path != "" || anyFormPath(p.Properties) {
			return true
		}
		for items := p.Items; items != nil; items = items.Items {
			if items.Path != "" || anyFormPath(items.Properties) {
				return true
			}
		}
	}
	return false
}

// WithoutFormPaths returns the descriptor without the Path of its parameters: what a host that does not announce them
// is sent, and therefore what such a host pins a run to. The descriptor itself is not changed, and one that names none
// is returned as it is. A path stands only on a parameter itself, so none is looked for deeper.
func (d Descriptor) WithoutFormPaths() Descriptor {
	if d.ParamsSchema == nil || !d.ParamsSchema.HasFormPaths() {
		return d
	}
	out := d.ParamsSchema.Clone()
	for name, p := range out.Properties {
		p.Path = ""
		out.Properties[name] = p
	}
	d.ParamsSchema = &out
	return d
}
