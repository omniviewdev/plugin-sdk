package view

import (
	"encoding/json"
	"strconv"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// SchemaID is the id of the JSON Schema of a view file.
const SchemaID = "https://omniview.dev/schema/view/v1.json"

type obj = map[string]any

// The words of JSON Schema that the schema writes more than twice. Its "type" is the member name memberType.
const (
	kwArray      = "array"
	kwConst      = "const"
	kwEnum       = "enum"
	kwNot        = "not"
	kwProperties = "properties"
	kwThen       = "then"
	kwString     = "string"
	kwMinLength  = "minLength"
	kwMaxItems   = "maxItems"
	kwMinItems   = "minItems"
	kwMaxLength  = "maxLength"
	kwPattern    = "pattern"
	kwRequired   = "required"
)

// Schema is the JSON Schema of a view file, for an editor. schema/view/v1.json holds it. A schema cannot state every
// rule of the format, so Check is the authority; the schema refuses no file that Check reads.
func Schema() ([]byte, error) {
	kinds := sectionKinds()
	sections := make([]any, 0, len(kinds))
	defs := obj{
		memberID: obj{
			memberType: kwString, kwPattern: "^[A-Za-z][A-Za-z0-9_-]{0," + strconv.Itoa(MaxIDBytes-1) + "}$",
			kwNot: obj{kwEnum: []string{"constructor", "prototype"}},
		},
		"name":     obj{memberType: kwString, kwMinLength: 1, kwMaxLength: MaxTitleUnits, kwPattern: `^\S(.*\S)?$`},
		"path":     obj{memberType: kwString, kwPattern: "^(/([^/~]|~0|~1)+)+$"},
		memberUnit: obj{kwEnum: unitIDs()},
		"row":      valueSchema(rowMembers(), memberLabel),
		"column":   valueSchema(columnMembers(), memberTitle),
		"meter":    memberSchema(meterMembers(), []string{memberID, memberLabel, memberValue}, meterProperties()),
	}
	for _, kind := range kinds {
		name := string(kind) + "Section"
		members := sectionMembers(kind)
		properties := obj{
			memberID: ref(memberID), memberKind: obj{kwConst: kind}, memberTitle: ref("name"),
			memberRows:    listSchema("row", MaxRows),
			memberMeters:  listSchema("meter", MaxRows),
			memberColumns: listSchema("column", MaxColumns),
			memberItems:   ref("path"),
		}
		defs[name] = memberSchema(members, members, properties)
		sections = append(sections, ref(name))
	}
	schema := memberSchema(viewMembers(), []string{memberFormat, memberKind, "type", memberSections}, obj{
		memberFormat:   obj{kwConst: Format},
		memberKind:     obj{kwConst: KindDetail},
		memberProvider: obj{memberType: kwString, kwMinLength: 1},
		memberType: obj{
			memberType: kwString, kwMaxLength: MaxTypeBytes,
			kwPattern: "^(" + kubernetesForm + "|" + versionedForm + "|" + wordForm + ")$",
		},
		memberRepresentations: obj{
			memberType: kwArray, kwMinItems: 1, kwMaxItems: MaxRepresentations, "uniqueItems": true,
			memberItems: obj{memberType: kwString, kwMinLength: 1, kwMaxLength: MaxTypeBytes},
		},
		memberSections: obj{memberType: kwArray, kwMinItems: 1, kwMaxItems: MaxSections, memberItems: obj{"oneOf": sections}},
	})
	schema["$schema"] = "https://json-schema.org/draft/2020-12/schema"
	schema["$id"] = SchemaID
	schema[memberTitle] = "Omniview view file"
	schema["description"] = "The Overview of one type of object, written as data. ov view check is the authority: " +
		"it also holds the rules that this schema does not."
	schema["$defs"] = defs
	data, err := json.MarshalIndent(schema, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func ref(name string) obj { return obj{"$ref": "#/$defs/" + name} }

func listSchema(item string, most int) obj {
	return obj{memberType: kwArray, kwMinItems: 1, kwMaxItems: most, memberItems: ref(item)}
}

// memberSchema is an object with the members of names and no other.
func memberSchema(names, required []string, properties obj) obj {
	kept := make(obj, len(names))
	for _, name := range names {
		kept[name] = properties[name]
	}
	return obj{memberType: "object", "additionalProperties": false, kwProperties: kept, kwRequired: required}
}

func meterProperties() obj {
	return obj{
		memberID: ref(memberID), memberLabel: ref("name"), memberValue: ref("path"), memberOf: ref("path"),
		memberUnit: ref(memberUnit),
	}
}

// valueSchema is a row or a column, which name names, with the members that only one cell has.
func valueSchema(members []string, name string) obj {
	out := memberSchema(members, []string{memberID, name, memberValue}, obj{
		memberID: ref(memberID), name: ref("name"), memberValue: ref("path"), memberUnit: ref(memberUnit),
		memberCell: obj{kwEnum: cellKinds()},
		memberRoles: obj{
			memberType: "object", "minProperties": 1, "maxProperties": resourcev2.MaxPresentationStatusRoles,
			"additionalProperties": obj{kwEnum: statusRoles()},
		},
	})
	out["allOf"] = []any{
		onlyFor(CellStatus, memberRoles),
		// A number, a quantity and a duration may have a unit: a quantity always, a duration only seconds.
		obj{"if": cellIs(CellQuantity), kwThen: obj{kwRequired: []string{memberUnit}}},
		obj{"if": cellIs(CellDuration), kwThen: obj{kwProperties: obj{memberUnit: obj{kwConst: unit.Seconds}}}},
		obj{
			"if":   cellIs(CellNumber, CellQuantity, CellDuration),
			"else": obj{kwNot: obj{kwRequired: []string{memberUnit}}},
		},
	}
	return out
}

// cellIs is the condition that a row or a column states one of cells.
func cellIs(cells ...CellKind) obj {
	return obj{kwProperties: obj{memberCell: obj{kwEnum: cells}}, kwRequired: []string{memberCell}}
}

// onlyFor requires member of the cell and refuses it of any other.
func onlyFor(cell CellKind, member string) obj {
	return obj{
		"if":   cellIs(cell),
		kwThen: obj{kwRequired: []string{member}},
		"else": obj{kwNot: obj{kwRequired: []string{member}}},
	}
}

func unitIDs() []unit.ID {
	entries := unit.All()
	ids := make([]unit.ID, len(entries))
	for i := range entries {
		ids[i] = entries[i].ID
	}
	return ids
}
