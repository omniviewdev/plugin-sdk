package action

import (
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Accessor reads an already domain-validated tagged value without converting or
// mutating it. Kind returns map, list, string, bool, int64, uint64, double, null,
// or timestamp. String reads string contents and the exact integer lexemes.
// Double reads a native float64, not a rounded integer or decimal lexeme.
type Accessor[V any] struct {
	Kind   func(V) string
	Object func(V) map[string]V
	List   func(V) []V
	String func(V) string
	Double func(V) float64
}

// ValidateInstance applies the shared assertions to an already domain-validated
// tagged value. It bounds assertion work, not the caller's depth, nodes or bytes.
func ValidateInstance[V any](schema Schema, value V, accessor Accessor[V]) error {
	validator, err := CompileSchema(schema)
	if err != nil {
		return err
	}
	return ValidateCompiledInstance(validator, value, accessor)
}

// ValidateCompiledInstance validates an already domain-validated tagged value
// against an admitted declaration without recompiling it.
func ValidateCompiledInstance[V any](validator *Validator, value V, accessor Accessor[V]) error {
	if err := validator.checkCompiled(); err != nil {
		return err
	}
	instance := instanceAssertions[V]{accessor: accessor, tagged: true, remaining: maxTaggedAssertionWork}
	return instance.check(&validator.root, value)
}

// ValidateJSONValue admits the declaration and validates one tools JSON value.
// For repeated validation, compile once with CompileSchema.
func ValidateJSONValue(schema Schema, data []byte) error {
	validator, err := CompileSchema(schema)
	if err != nil {
		return err
	}
	return validator.ValidateJSON(data)
}

// Raw JSON has no fixed-width numeric tags. This private kind bypasses them
// rather than choosing a lossy representation for a raw number.
const rawNumberKind = "json-number"

var rawAccessor = Accessor[any]{
	Kind: func(value any) string {
		switch value.(type) {
		case map[string]any:
			return "map"
		case []any:
			return "list"
		case json.Number:
			return rawNumberKind
		case bool:
			return "bool"
		case string:
			return "string"
		default:
			return "null"
		}
	},
	Object: func(value any) map[string]any { return value.(map[string]any) },
	List:   func(value any) []any { return value.([]any) },
	String: func(value any) string {
		if number, ok := value.(json.Number); ok {
			return string(number)
		}
		return value.(string)
	},
}

// Tagged instances pay for assertions actually visited. Large typed arrays do
// not share the conservative quadratic work cap for raw tools JSON.
const (
	maxTaggedAssertionWork = 1_000_000
	taggedWorkBytes        = 64
)

type instanceAssertions[V any] struct {
	accessor  Accessor[V]
	tagged    bool
	remaining int
}

func (v *instanceAssertions[V]) charge(cost int) error {
	if v.tagged {
		v.remaining -= cost
		if v.remaining < 0 {
			return limitError("tagged schema validation exceeds work budget")
		}
	}
	return nil
}

func (v *instanceAssertions[V]) chargeText(text string) error {
	return v.charge(1 + len(text)/taggedWorkBytes)
}

func (v *instanceAssertions[V]) check(p *compiledNode, value V) error {
	if err := v.charge(1); err != nil {
		return err
	}
	kind := v.accessor.Kind(value)
	switch p.typ {
	case SchemaObject:
		if kind != "map" {
			return errors.New("schema requires object")
		}
		return v.object(p, v.accessor.Object(value))
	case SchemaArray:
		if kind != "list" {
			return errors.New("schema requires array")
		}
		if p.items != nil {
			for _, item := range v.accessor.List(value) {
				if err := v.check(p.items, item); err != nil {
					return err
				}
			}
		}
	case SchemaString:
		if kind != "string" {
			return errors.New("schema requires string")
		}
		if p.enum != nil || p.minLength != 0 {
			text := v.accessor.String(value)
			if p.enum != nil {
				if err := v.chargeText(text); err != nil {
					return err
				}
				if _, found := p.enum[text]; !found {
					return errors.New("string is outside schema enum")
				}
			}
			if p.minLength != 0 {
				if err := v.chargeText(text); err != nil {
					return err
				}
				if uint64(utf8.RuneCountInString(text)) < p.minLength {
					return errors.New("string is shorter than schema minLength")
				}
			}
		}
	case SchemaBoolean:
		if kind != "bool" {
			return errors.New("schema requires boolean")
		}
	case SchemaInteger, SchemaNumber:
		return v.numeric(p, value, kind)
	}
	return nil
}

func (v *instanceAssertions[V]) object(p *compiledNode, object map[string]V) error {
	for _, name := range p.required {
		if err := v.chargeText(name); err != nil {
			return err
		}
		if _, ok := object[name]; !ok {
			return errors.New("required schema property is missing")
		}
	}
	if p.closed && len(object) > len(p.properties) {
		return errors.New("schema forbids additional properties")
	}
	if p.closed || len(object) < len(p.properties) {
		for name, value := range object {
			if err := v.chargeText(name); err != nil {
				return err
			}
			property, found := p.properties[name]
			if !found {
				if p.closed {
					return errors.New("schema forbids additional properties")
				}
				continue
			}
			if err := v.check(property, value); err != nil {
				return err
			}
		}
		return nil
	}
	for name, property := range p.properties {
		if err := v.chargeText(name); err != nil {
			return err
		}
		if value, ok := object[name]; ok {
			if err := v.check(property, value); err != nil {
				return err
			}
		}
	}
	return nil
}

func (v *instanceAssertions[V]) numeric(p *compiledNode, value V, kind string) error {
	bounded := p.minimum != nil || p.maximum != nil
	integer := p.typ == SchemaInteger
	var number big.Rat
	switch kind {
	case "int64":
		n, err := strconv.ParseInt(v.accessor.String(value), 10, 64)
		if err != nil {
			return errors.New("invalid signed schema value")
		}
		if !bounded {
			return nil
		}
		number.SetInt64(n)
	case "uint64":
		n, err := strconv.ParseUint(v.accessor.String(value), 10, 64)
		if err != nil {
			return errors.New("invalid unsigned schema value")
		}
		if !bounded {
			return nil
		}
		var unsigned big.Int
		number.SetInt(unsigned.SetUint64(n))
	case "double":
		n := v.accessor.Double(value)
		if math.IsInf(n, 0) || math.IsNaN(n) {
			return errors.New("nonfinite schema value")
		}
		if integer && math.Trunc(n) != n {
			return errors.New("schema requires integral number")
		}
		if !bounded {
			return nil
		}
		number.SetFloat64(n)
	case rawNumberKind:
		if !bounded && !integer {
			return nil
		}
		text := v.accessor.String(value)
		if !bounded && strings.IndexAny(text, ".eE") < 0 {
			return nil
		}
		if err := exactNumber(&number, text); err != nil {
			return err
		}
		if integer && !number.IsInt() {
			return errors.New("schema requires integral number")
		}
	default:
		return errors.New("schema requires numeric value")
	}
	return v.checkNumericBounds(p, &number)
}

func (v *instanceAssertions[V]) checkNumericBounds(p *compiledNode, value *big.Rat) error {
	var words rationalWords
	if v.tagged {
		words = countRationalWords(value)
		if err := v.charge(words.numerator + words.denominator); err != nil {
			return err
		}
	}
	// Charge for the cross products before comparing the exact rationals.
	if p.minimum != nil {
		if err := v.charge(words.compareWork(p.minimum.words)); err != nil {
			return err
		}
		if value.Cmp(&p.minimum.value) < 0 {
			return errors.New("number is below schema minimum")
		}
	}
	if p.maximum != nil {
		if err := v.charge(words.compareWork(p.maximum.words)); err != nil {
			return err
		}
		if value.Cmp(&p.maximum.value) > 0 {
			return errors.New("number exceeds schema maximum")
		}
	}
	return nil
}
