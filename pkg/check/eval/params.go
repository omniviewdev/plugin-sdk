package eval

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"

	"cel.dev/cel-go/common/types"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/check"
)

// Overrides are the values that a person gave the params of a check, by name, each as one JSON value.
type Overrides = map[string]json.RawMessage

// paramSet is the typed params of a check: their names, their types for the checker and what it takes to bind
// a value to each.
type paramSet struct {
	// decls holds the params ordered by name.
	decls []paramDecl
	// fields is the type of each param for the checker, by name.
	fields map[string]*types.Type
	// defaults are the values of the params that have a default, bound once.
	defaults map[string]any
}

type paramDecl struct {
	name      string
	property  action.SchemaProperty
	validator *action.Validator
	fallback  json.RawMessage
}

// newParamSet compiles the schema of each param and binds the defaults.
func newParamSet(params map[string]check.Param) (*paramSet, error) {
	set := &paramSet{
		decls:    make([]paramDecl, 0, len(params)),
		fields:   make(map[string]*types.Type, len(params)),
		defaults: nil,
	}
	for _, name := range slices.Sorted(maps.Keys(params)) {
		param := params[name]
		closed := false
		validator, err := action.CompileSchema(action.Schema{
			Properties:           map[string]action.SchemaProperty{name: param.Schema},
			Required:             nil,
			Description:          "",
			AdditionalProperties: &closed,
		})
		if err != nil {
			return nil, err
		}
		set.decls = append(
			set.decls,
			paramDecl{
				name:      name,
				property:  param.Schema,
				validator: validator,
				fallback:  param.Default,
			},
		)
		set.fields[name] = paramType(param.Schema)
	}
	defaults, err := set.bind(nil)
	if err != nil {
		return nil, err
	}
	set.defaults = defaults
	return set, nil
}

// paramError says which param a value was refused for, and why.
type paramError struct {
	name string
	err  error
}

func (e paramError) Error() string { return fmt.Sprintf("the value of %s: %v", e.name, e.err) }
func (e paramError) Unwrap() error { return e.err }

// bind returns the defaults and then the overrides, each checked against the schema of its param.
func (s *paramSet) bind(overrides Overrides) (map[string]any, error) {
	for _, name := range slices.Sorted(maps.Keys(overrides)) {
		if !slices.ContainsFunc(s.decls, func(d paramDecl) bool { return d.name == name }) {
			return nil, paramError{name: name, err: errors.New("the check has no such parameter")}
		}
	}
	if len(overrides) == 0 && s.defaults != nil {
		return s.defaults, nil
	}
	values := make(map[string]any, len(s.decls))
	for i := range s.decls {
		decl := &s.decls[i]
		raw, overridden := overrides[decl.name]
		if !overridden {
			raw = decl.fallback
			if len(raw) == 0 {
				continue
			}
		}
		value, err := decl.value(raw)
		if err != nil {
			return nil, paramError{name: decl.name, err: err}
		}
		values[decl.name] = value
	}
	return values, nil
}

// value checks one JSON value against the schema of the param, and converts it to the CEL value of its type.
func (d *paramDecl) value(raw json.RawMessage) (any, error) {
	wrapped := make([]byte, 0, len(raw)+len(d.name)+len(`{"":}`))
	wrapped = append(wrapped, `{"`...)
	wrapped = append(wrapped, d.name...)
	wrapped = append(wrapped, `":`...)
	wrapped = append(wrapped, raw...)
	wrapped = append(wrapped, '}')
	if err := d.validator.ValidateJSON(wrapped); err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		return nil, err
	}
	return nativeValue(d.property, decoded)
}

// paramType is the type of a param for the checker.
func paramType(property action.SchemaProperty) *types.Type {
	switch property.Type {
	case action.SchemaString:
		return types.StringType
	case action.SchemaInteger:
		return types.IntType
	case action.SchemaNumber:
		return types.DoubleType
	case action.SchemaBoolean:
		return types.BoolType
	case action.SchemaArray:
		if property.Items != nil {
			return types.NewListType(paramType(*property.Items))
		}
		return types.NewListType(types.DynType)
	case action.SchemaObject:
		return types.NewMapType(types.StringType, types.DynType)
	}
	return types.DynType
}

var errParamType = errors.New("the value does not have the type of its schema")

// nativeValue converts a decoded JSON value, whose numbers are json.Number, to the Go value that CEL reads as
// the type of its schema: int64 for an integer, float64 for a number, and lists and maps of the same.
func nativeValue(property action.SchemaProperty, decoded any) (any, error) {
	switch property.Type {
	case action.SchemaString:
		if text, ok := decoded.(string); ok {
			return text, nil
		}
	case action.SchemaBoolean:
		if flag, ok := decoded.(bool); ok {
			return flag, nil
		}
	case action.SchemaInteger:
		if number, ok := decoded.(json.Number); ok {
			return integerValue(number)
		}
	case action.SchemaNumber:
		if number, ok := decoded.(json.Number); ok {
			return numberValue(number)
		}
	case action.SchemaArray:
		if list, ok := decoded.([]any); ok {
			return nativeList(property.Items, list)
		}
	case action.SchemaObject:
		if object, ok := decoded.(map[string]any); ok {
			return nativeObject(property.Properties, object)
		}
	}
	return nil, errParamType
}

func nativeList(items *action.SchemaProperty, list []any) (any, error) {
	out := make([]any, len(list))
	for i, element := range list {
		var err error
		if items != nil {
			out[i], err = nativeValue(*items, element)
		} else {
			out[i], err = dynamicValue(element)
		}
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func nativeObject(properties map[string]action.SchemaProperty, object map[string]any) (any, error) {
	out := make(map[string]any, len(object))
	for name, member := range object {
		var err error
		if declared, ok := properties[name]; ok {
			out[name], err = nativeValue(declared, member)
		} else {
			out[name], err = dynamicValue(member)
		}
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// dynamicValue converts a decoded JSON value that no schema types: an integral number that fits is an int64, any other
// number a float64.
func dynamicValue(decoded any) (any, error) {
	switch v := decoded.(type) {
	case json.Number:
		if i, err := integerValue(v); err == nil {
			return i, nil
		}
		return numberValue(v)
	case []any:
		return nativeList(nil, v)
	case map[string]any:
		return nativeObject(nil, v)
	default:
		return v, nil
	}
}

func integerValue(number json.Number) (int64, error) {
	if i, err := strconv.ParseInt(number.String(), 10, 64); err == nil {
		return i, nil
	}
	f, err := strconv.ParseFloat(number.String(), 64)
	// 2^63 is the first float64 that an int64 cannot hold.
	if err != nil || f != math.Trunc(f) || f < float64(math.MinInt64) ||
		f >= -float64(math.MinInt64) {
		return 0, errParamType
	}
	return int64(f), nil
}

func numberValue(number json.Number) (float64, error) {
	f, err := strconv.ParseFloat(number.String(), 64)
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
		return 0, errParamType
	}
	return f, nil
}
