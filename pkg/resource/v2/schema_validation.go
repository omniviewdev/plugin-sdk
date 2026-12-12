package resourcev2

import (
	"errors"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

func actionValidationError(err error) error {
	if err == nil {
		return nil
	}
	return actionBoundaryError(err, err.Error())
}

func actionBoundaryError(err error, detail string) error {
	if errors.Is(err, sdkaction.ErrLimit) {
		return limited(detail)
	}
	return invalid(detail)
}

var valueSchemaAccessor = sdkaction.Accessor[Value]{
	Kind:   func(v Value) string { return v.Kind },
	Object: func(v Value) map[string]Value { return v.Map },
	List:   func(v Value) []Value { return v.List },
	String: func(v Value) string {
		switch v.Kind {
		case valueKindInt64:
			return v.Int
		case valueKindUint64:
			return v.Uint
		default:
			return v.String
		}
	},
	Double: func(v Value) float64 { return v.Double },
}

// CompileSchema prepares a shared schema for repeated resource value validation.
func CompileSchema(s sdkaction.Schema) (*sdkaction.Validator, error) {
	validator, err := sdkaction.CompileSchema(s)
	return validator, actionValidationError(err)
}

// ValidateSchemaValue admits a tagged value and checks the shared schema
// without changing the value or its numeric kind.
func ValidateSchemaValue(s sdkaction.Schema, v Value) error {
	if err := ValidateValue(v); err != nil {
		return err
	}
	return actionValidationError(sdkaction.ValidateInstance(s, v, valueSchemaAccessor))
}

// ValidateCompiledSchemaValue admits a tagged value and applies an already
// compiled schema without changing the value or its numeric kind.
func ValidateCompiledSchemaValue(validator *sdkaction.Validator, v Value) error {
	if err := ValidateValue(v); err != nil {
		return err
	}
	return actionValidationError(sdkaction.ValidateCompiledInstance(validator, v, valueSchemaAccessor))
}

// ValidateActionInput checks declared action input without applying defaults.
func ValidateActionInput(d sdkaction.Descriptor, v Value) error {
	if d.ParamsSchema != nil {
		return ValidateSchemaValue(*d.ParamsSchema, v)
	}
	return ValidateValue(v)
}

// ValidateActionOutput checks declared successful action output.
func ValidateActionOutput(d sdkaction.Descriptor, v Value) error {
	if d.OutputSchema != nil {
		return ValidateSchemaValue(*d.OutputSchema, v)
	}
	return ValidateValue(v)
}
