package action

import (
	"encoding/json"
	"errors"
)

// UnmarshalJSON accepts only the object-root D4 vocabulary. It leaves the
// receiver unchanged on failure.
func (s *Schema) UnmarshalJSON(data []byte) error {
	root, err := readSchemaProperty(data, true)
	if err != nil {
		return err
	}
	*s = Schema{
		Properties:               root.Properties,
		Required:                 root.Required,
		Description:              root.Description,
		AdditionalProperties:     root.AdditionalProperties,
		explicitEmptyDescription: root.explicitEmptyDescription,
	}
	return nil
}

// UnmarshalJSON accepts one D4 schema node, without an object-root restriction.
func (p *SchemaProperty) UnmarshalJSON(data []byte) error {
	property, err := readSchemaProperty(data, false)
	if err != nil {
		return err
	}
	*p = property
	return nil
}

func readSchemaProperty(data []byte, objectRoot bool) (SchemaProperty, error) {
	raw, _, err := readJSON(data, toolJSONLimits, true)
	if err != nil {
		return SchemaProperty{}, err
	}
	property, err := schemaPropertyFromJSON(raw)
	if err != nil {
		return SchemaProperty{}, err
	}
	if objectRoot && property.Type != SchemaObject {
		return SchemaProperty{}, errors.New("schema root requires explicit object type")
	}
	if objectRoot && property.Title != "" {
		return SchemaProperty{}, errors.New("a schema root takes no title")
	}
	if objectRoot && property.Path != "" {
		return SchemaProperty{}, errors.New("a schema root takes no path")
	}
	var budget schemaBudget
	if err := budget.property(property, 1, nil); err != nil {
		return SchemaProperty{}, err
	}
	return property, nil
}

func schemaPropertyFromJSON(raw any) (SchemaProperty, error) {
	object, ok := raw.(map[string]any)
	if !ok {
		return SchemaProperty{}, errors.New("schema node must be an object")
	}
	typ, ok := object["type"].(string)
	if !ok {
		return SchemaProperty{}, errors.New("schema node requires explicit type")
	}
	p := SchemaProperty{Type: SchemaType(typ)}
	for keyword, value := range object {
		switch keyword {
		case "type":
		case "description":
			text, ok := value.(string)
			if !ok {
				return SchemaProperty{}, errors.New("schema description must be a string")
			}
			p.Description = text
			p.explicitEmptyDescription = text == ""
		case "title":
			text, isText := value.(string)
			if !isText || text == "" {
				return SchemaProperty{}, errors.New("schema title must be a non-empty string")
			}
			p.Title = text
		case "path":
			text, isText := value.(string)
			if !isText || text == "" {
				return SchemaProperty{}, errors.New("schema path must be a non-empty string")
			}
			p.Path = text
		case defaultMember:
			switch value.(type) {
			case string, bool, json.Number:
			default:
				return SchemaProperty{}, errors.New("schema default must be a string, a number or a boolean")
			}
			text, err := json.Marshal(value)
			if err != nil {
				return SchemaProperty{}, err
			}
			p.Default = text
		case "required", "enum":
			list, err := schemaStrings(value)
			if err != nil {
				return SchemaProperty{}, err
			}
			if keyword == "required" {
				p.Required = list
			} else {
				p.Enum = list
			}
		case "minimum", "maximum":
			number, ok := value.(json.Number)
			if !ok {
				return SchemaProperty{}, errors.New("schema bound must be a JSON number")
			}
			if keyword == "minimum" {
				p.Minimum = &number
			} else {
				p.Maximum = &number
			}
		case "minLength":
			number, ok := value.(json.Number)
			if !ok {
				return SchemaProperty{}, errors.New("schema count must be a nonnegative integer")
			}
			count, err := schemaCount(string(number))
			if err != nil {
				return SchemaProperty{}, err
			}
			p.MinLength = &count
		case "properties":
			members, ok := value.(map[string]any)
			if !ok {
				return SchemaProperty{}, errors.New("schema properties must be an object")
			}
			p.Properties = make(map[string]SchemaProperty, len(members))
			for name, rawChild := range members {
				child, err := schemaPropertyFromJSON(rawChild)
				if err != nil {
					return SchemaProperty{}, err
				}
				p.Properties[name] = child
			}
		case "additionalProperties":
			additional, ok := value.(bool)
			if !ok {
				return SchemaProperty{}, errors.New("schema additionalProperties must be a boolean")
			}
			p.AdditionalProperties = &additional
		case "items":
			items, err := schemaPropertyFromJSON(value)
			if err != nil {
				return SchemaProperty{}, err
			}
			p.Items = &items
		default:
			return SchemaProperty{}, errors.New("unsupported schema keyword")
		}
	}
	return p, nil
}

func schemaStrings(raw any) ([]string, error) {
	list, ok := raw.([]any)
	if !ok {
		return nil, errors.New("schema requires an array of strings")
	}
	strings := make([]string, len(list))
	for i, item := range list {
		text, ok := item.(string)
		if !ok {
			return nil, errors.New("schema requires an array of strings")
		}
		strings[i] = text
	}
	return strings, nil
}
