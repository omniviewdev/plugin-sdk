package action

import (
	"encoding/json"
	"errors"
	"math/big"
	"slices"
	"strconv"
	"unicode/utf8"
)

const (
	maxSchemaExpansion = 10000
	maxValidationWork  = 1000000
)

// ValidateSchema admits the typed declaration and bounds its compact wire size
// and assertion tree without serializing or compiling a second schema.
func ValidateSchema(s Schema) error {
	_, err := inspectSchema(s)
	return err
}

func inspectSchema(s Schema) (schemaBudget, error) {
	var budget schemaBudget
	err := budget.property(s.root(), 1, nil)
	return budget, err
}

// The declaration work is the JSON node count plus the schema node count.
// Count repeated uses of Items separately; Go pointer sharing must not expand
// into an unbounded declaration on the wire.
type schemaBudget struct{ bytes, nodes, schemas int }

func (b schemaBudget) work() int { return b.nodes + b.schemas }

func (b *schemaBudget) add(depth, nodes, bytes int) error {
	b.nodes += nodes
	b.bytes += bytes
	if depth > toolJSONDepth {
		return limitError("schema depth exceeds structural budget")
	}
	if b.work() > maxSchemaExpansion {
		return limitError("schema declaration exceeds work budget")
	}
	if b.bytes > toolJSONLimits.bytes {
		return limitError("JSON exceeds byte budget")
	}
	return nil
}

// property admits a declaration and optionally builds its immutable assertions.
func (b *schemaBudget) property(p SchemaProperty, depth int, out *compiledNode) error {
	switch p.Type {
	case SchemaString, SchemaInteger, SchemaNumber, SchemaBoolean, SchemaObject, SchemaArray:
	default:
		return errors.New("unsupported schema type")
	}
	b.schemas++
	if err := b.add(depth+1, 2, len(`{"type":""}`)+len(p.Type)); err != nil {
		return err
	}
	if out != nil {
		out.typ = p.Type
	}
	if p.hasDescription() {
		if err := b.add(depth+1, 1, len(`,"description":`)); err != nil {
			return err
		}
		if err := b.quoted(depth+1, p.Description); err != nil {
			return err
		}
	}
	if err := b.formHints(p, depth+1); err != nil {
		return err
	}
	if err := b.formPath(p, depth+1); err != nil {
		return err
	}
	if p.Minimum != nil || p.Maximum != nil {
		if p.Type != SchemaInteger && p.Type != SchemaNumber {
			return errors.New("schema bounds require numeric type")
		}
		if err := b.bounds(p, depth+1, out); err != nil {
			return err
		}
	}
	if p.Enum != nil || p.MinLength != nil {
		if p.Type != SchemaString {
			return errors.New("schema enum and minLength require string type")
		}
		if p.Enum != nil && len(p.Enum) == 0 {
			return errors.New("schema enum must not be empty")
		}
		enum, err := b.strings("enum", p.Enum, depth+1, out != nil)
		if err != nil {
			return err
		}
		if out != nil {
			out.enum = enum
		}
		if p.MinLength != nil {
			if *p.MinLength > maxSchemaCount {
				return limitError("schema count exceeds platform integer range")
			}
			var digits [20]byte
			size := len(strconv.AppendUint(digits[:0], *p.MinLength, 10))
			if err := b.add(depth+1, 1, len(`,"minLength":`)+size); err != nil {
				return err
			}
			if out != nil {
				out.minLength = *p.MinLength
			}
		}
	}
	if p.Properties != nil || p.Required != nil || p.AdditionalProperties != nil {
		if p.Type != SchemaObject {
			return errors.New("schema properties, required and additionalProperties require object type")
		}
		if err := b.object(p, depth+1, out); err != nil {
			return err
		}
	}
	if p.Items != nil {
		if p.Type != SchemaArray {
			return errors.New("schema items requires array type")
		}
		if p.Items.Default != nil {
			return errors.New("schema items have no default: no element is ever left unsent")
		}
		if err := b.add(depth+1, 0, len(`,"items":`)); err != nil {
			return err
		}
		var items *compiledNode
		if out != nil {
			items = new(compiledNode)
			out.items = items
		}
		return b.property(*p.Items, depth+1, items)
	}
	return nil
}

func (b *schemaBudget) bounds(p SchemaProperty, depth int, out *compiledNode) error {
	if err := b.number("minimum", p.Minimum, depth); err != nil {
		return err
	}
	if err := b.number("maximum", p.Maximum, depth); err != nil {
		return err
	}
	var min, max big.Rat
	var minimum, maximum *big.Rat
	switch {
	case out != nil:
		if p.Minimum != nil {
			out.minimum = new(compiledBound)
			minimum = &out.minimum.value
		}
		if p.Maximum != nil {
			out.maximum = new(compiledBound)
			maximum = &out.maximum.value
		}
	case p.Minimum != nil && p.Maximum != nil:
		minimum, maximum = &min, &max
	}
	if minimum != nil {
		if err := exactNumber(minimum, string(*p.Minimum)); err != nil {
			return err
		}
		if out != nil {
			out.minimum.words = countRationalWords(minimum)
		}
	}
	if maximum != nil {
		if err := exactNumber(maximum, string(*p.Maximum)); err != nil {
			return err
		}
		if out != nil {
			out.maximum.words = countRationalWords(maximum)
		}
	}
	if minimum != nil && maximum != nil && minimum.Cmp(maximum) > 0 {
		return errors.New("schema minimum exceeds maximum")
	}
	return nil
}

func (b *schemaBudget) number(keyword string, n *json.Number, depth int) error {
	if n == nil {
		return nil
	}
	if err := checkSchemaNumber(string(*n)); err != nil {
		return err
	}
	return b.add(depth, 1, len(keyword)+4+len(*n))
}

func (b *schemaBudget) object(p SchemaProperty, depth int, out *compiledNode) error {
	if _, err := b.strings("required", p.Required, depth, false); err != nil {
		return err
	}
	for _, name := range p.Required {
		if p.Properties[name].Default != nil {
			return errors.New("a required schema property has no default: it is always sent")
		}
	}
	if out != nil && len(p.Required) > 0 {
		out.required = slices.Clone(p.Required)
	}
	if p.AdditionalProperties != nil {
		// The tools budget counted this edge as a boolean schema.
		b.schemas++
		size := len(`,"additionalProperties":false`)
		if *p.AdditionalProperties {
			size--
		} else if out != nil {
			out.closed = true
		}
		if err := b.add(depth, 1, size); err != nil {
			return err
		}
	}
	if p.Properties == nil {
		return nil
	}
	// Each property adds one colon; all but one add a separating comma.
	size := len(`,"properties":{}`) + max(0, 2*len(p.Properties)-1)
	if err := b.add(depth, 1, size); err != nil {
		return err
	}
	// Each child costs at least an object, a type, and a schema node.
	if len(p.Properties) > (maxSchemaExpansion-b.work())/3 {
		return limitError("schema declaration exceeds work budget")
	}
	if out != nil && len(p.Properties) > 0 {
		out.properties = make(map[string]*compiledNode, len(p.Properties))
	}
	for name, property := range p.Properties {
		if name == "" {
			return errors.New("schema property name must not be empty")
		}
		if err := b.quoted(depth+1, name); err != nil {
			return err
		}
		var compiled *compiledNode
		if out != nil {
			compiled = new(compiledNode)
			out.properties[name] = compiled
		}
		if err := b.property(property, depth+1, compiled); err != nil {
			return err
		}
	}
	return nil
}

func (b *schemaBudget) strings(keyword string, list []string, depth int, keep bool) (map[string]struct{}, error) {
	if list == nil {
		return nil, nil
	}
	listDepth := depth
	if len(list) != 0 {
		listDepth++
	}
	if err := b.add(listDepth, 1+len(list), len(keyword)+4+2+max(0, len(list)-1)); err != nil {
		return nil, err
	}
	var seen map[string]struct{}
	if len(list) > 1 || keep {
		seen = make(map[string]struct{}, len(list))
	}
	for _, text := range list {
		if keyword == "required" && text == "" {
			return nil, errors.New("schema required name must not be empty")
		}
		if err := b.quoted(listDepth, text); err != nil {
			return nil, err
		}
		if seen != nil {
			if _, found := seen[text]; found {
				// keyword is a static name, never a user-supplied property.
				return nil, errors.New("duplicate schema " + keyword + " member")
			}
			seen[text] = struct{}{}
		}
	}
	return seen, nil
}

func (b *schemaBudget) quoted(depth int, text string) error {
	if len(text) > toolJSONLimits.bytes-b.bytes-2 {
		return limitError("JSON exceeds byte budget")
	}
	if !utf8.ValidString(text) {
		return errors.New("invalid schema UTF-8")
	}
	return b.add(depth, 0, quotedJSONSize(text))
}

func checkJSONInstanceWork(work, nodes int) error {
	// Retain the prior tools contract's conservative work bound. Divide first
	// so growing either tree never overflows the accounting arithmetic.
	if work > maxValidationWork/nodes/nodes {
		return limitError("schema validation exceeds work budget")
	}
	return nil
}
