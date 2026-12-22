package plugin

import (
	"google.golang.org/protobuf/reflect/protoreflect"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// The bounds of a type's presentation (resourcev2.TypePresentation) are held on the
// raw bytes, before the generated decoder builds a list, a string or a map entry of
// it: a count over its limit and a text over its limit are refused as the frame is
// walked. ValidateCatalog holds the same bounds again on the decoded value.

// presentationEnumBytes bounds the text of a cell kind, a role and a list mode, each
// of which is a short word of a closed set.
const presentationEnumBytes = 16

const presentationFile = "proto/resource/v2/domain.proto"

// The messages and fields of a type's presentation that carry a bound.
const (
	typePresentationMessage protoreflect.Name = "TypePresentation"
	fieldPathMessage        protoreflect.Name = "FieldPath"
	columnHintMessage       protoreflect.Name = "ColumnHint"
	statusRoleMessage       protoreflect.Name = "StatusRole"
	conditionsHintMessage   protoreflect.Name = "ConditionsHint"
	statusConditionMessage  protoreflect.Name = "StatusCondition"

	// Field numbers are untyped so that a switch on one is not an enum switch.
	presentationColumnsField       = 1
	presentationStatusRolesField   = 4
	presentationReadOnlyPathsField = 6
	presentationGroupField         = 7
	presentationListField          = 8
	presentationConditionsField    = 9
	fieldPathSegmentsField         = 1
	columnIDField                  = 1
	columnTitleField               = 2
	columnCellField                = 4
	columnDescriptionField         = 6
	statusRoleWordField            = 1
)

// presentationWireLimit bounds the repeated fields of a type's presentation: the
// limit of the field, or 0 for a field that has none, and the slot of its counter.
// Slot separates the counters of one message's bounded repeated fields.
func presentationWireLimit(d protoreflect.MessageDescriptor, number protoreflect.FieldNumber) (int, int) {
	limit, slot := 0, 0
	switch d.Name() {
	case typePresentationMessage:
		switch int32(number) {
		case presentationColumnsField:
			limit, slot = resourcev2.MaxPresentationColumns, 0
		case presentationStatusRolesField:
			limit, slot = resourcev2.MaxPresentationStatusRoles, 1
		case presentationReadOnlyPathsField:
			limit, slot = resourcev2.MaxPresentationReadOnlyPaths, 2
		case presentationConditionsField:
			limit, slot = resourcev2.MaxPresentationStatusConditions, 3
		}
	case fieldPathMessage:
		if number == fieldPathSegmentsField {
			limit = resourcev2.MaxFieldPathSegments
		}
	}
	if limit != 0 && d.ParentFile().Path() != presentationFile {
		return 0, 0
	}
	return limit, slot
}

// presentationTextLimit is the byte limit of a text field of a type's presentation,
// or 0 for a field that is not one.
func presentationTextLimit(f protoreflect.FieldDescriptor) int {
	if f.Kind() != protoreflect.StringKind {
		return 0
	}
	d := f.ContainingMessage()
	limit := 0
	switch d.Name() {
	case fieldPathMessage:
		limit = resourcev2.MaxFieldPathSegmentBytes
	case columnHintMessage:
		limit = columnTextLimit(f.Number())
	case statusRoleMessage:
		limit = presentationEnumBytes
		if f.Number() == statusRoleWordField {
			limit = resourcev2.MaxStatusWordBytes
		}
	case statusConditionMessage:
		// A condition type and two status words.
		limit = resourcev2.MaxStatusWordBytes
	case conditionsHintMessage:
		// The members of a condition are keys, like a segment of a path.
		limit = resourcev2.MaxFieldPathSegmentBytes
	case typePresentationMessage:
		switch int32(f.Number()) {
		case presentationGroupField:
			limit = resourcev2.MaxPresentationGroupBytes
		case presentationListField:
			limit = presentationEnumBytes
		}
	}
	if limit != 0 && d.ParentFile().Path() != presentationFile {
		return 0
	}
	return limit
}

// columnTextLimit is the byte limit of a text field of a column hint.
func columnTextLimit(number protoreflect.FieldNumber) int {
	switch int32(number) {
	case columnIDField:
		return resourcev2.MaxColumnIDBytes
	case columnTitleField:
		return resourcev2.MaxColumnTitleBytes
	case columnCellField:
		return presentationEnumBytes
	case columnDescriptionField:
		return resourcev2.MaxColumnDescriptionBytes
	}
	return 0
}
