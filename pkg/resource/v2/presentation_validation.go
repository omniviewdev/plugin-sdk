package resourcev2

import (
	"math"
	"sort"
	"strings"
)

// ValidateResourceDefinition bounds and admits presentation metadata before
// transport serialization. Extractors never confer identity or access.
func ValidateResourceDefinition(v ResourceDefinition) error {
	if err := admission(v); err != nil {
		return err
	}
	seen := map[string]bool{}
	for i := range v.ColumnDefs {
		column := &v.ColumnDefs[i]
		if err := text(column.ID, true); err != nil {
			return err
		}
		if seen[column.ID] {
			return invalid("duplicate presentation column")
		}
		seen[column.ID] = true
		if column.Width < 0 {
			return invalid("negative presentation column width")
		}
		if column.ResourceLink != nil {
			if err := validateResourceLink(*column.ResourceLink); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateResourceLink(v ResourceLink) error {
	if err := text(v.IDAccessor, true); err != nil {
		return err
	}
	if err := validateResourceLinkType(v); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, extractor := range v.ScopeAccessors {
		if err := validateScopeExtractor(extractor); err != nil {
			return err
		}
		if seen[extractor.Dimension] {
			return invalid("duplicate resource link scope dimension")
		}
		seen[extractor.Dimension] = true
	}
	return nil
}

func validateResourceLinkType(v ResourceLink) error {
	if v.Type != "" {
		if v.TypeAccessor != "" || len(v.TypeMap) != 0 {
			return invalid("resource link has conflicting type selectors")
		}
		return nil
	}
	if v.TypeAccessor == "" || len(v.TypeMap) == 0 {
		return invalid("resource link lacks explicit type mapping")
	}
	for native, canonical := range v.TypeMap {
		if err := text(native, true); err != nil {
			return err
		}
		if err := text(canonical, true); err != nil {
			return err
		}
	}
	return nil
}

// ValidateResourceGroups rejects duplicate groups and repeated resource types within each group.
func ValidateResourceGroups(v []ResourceGroup) error {
	if err := admission(v); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, group := range v {
		if err := text(group.ID, true); err != nil {
			return err
		}
		if seen[group.ID] {
			return invalid("duplicate resource group")
		}
		seen[group.ID] = true
		types := map[string]bool{}
		for _, id := range group.Resources {
			if err := text(id, true); err != nil {
				return err
			}
			if types[id] {
				return invalid("duplicate group resource type")
			}
			types[id] = true
		}
	}
	return nil
}

// ValidateActionDescriptors checks the shape of each descriptor: explicit scope,
// bounded members and bounded parameter, output and progress schemas. It is the
// check a descriptor passes when it is decoded, so it never applies the
// authoring rules of ValidateActionCatalog: a descriptor stored or sent by an
// older version must stay readable.
func ValidateActionDescriptors(v []ActionDescriptor) error {
	if err := admission(v); err != nil {
		return err
	}
	for i := range v {
		if err := validateActionDescriptor(&v[i]); err != nil {
			return err
		}
	}
	return nil
}

// ValidateActionCatalog checks a catalog a plugin produces: the shape of every
// descriptor, unique IDs, a Confirmation on every visible dangerous action, and
// {name} only in the confirmation of an instance action (no other scope has a
// target with a name). It never runs on the host's side of the wire, so a
// catalog written by an older plugin still decodes there.
func ValidateActionCatalog(v []ActionDescriptor) error {
	if err := ValidateActionDescriptors(v); err != nil {
		return err
	}
	seen := make(map[string]bool, len(v))
	for i := range v {
		action := &v[i]
		if seen[action.ID] {
			return invalid("duplicate action descriptor")
		}
		seen[action.ID] = true
		if action.Dangerous && !action.Hidden && action.Confirmation == nil {
			return invalid("dangerous action requires confirmation")
		}
		if action.Scope != ActionScopeInstance && action.Confirmation != nil &&
			(strings.Contains(action.Confirmation.Title, actionNamePlaceholder) ||
				strings.Contains(action.Confirmation.Message, actionNamePlaceholder)) {
			return invalid("action confirmation names a target the scope does not have")
		}
	}
	return nil
}

const (
	actionNamePlaceholder      = "{name}"
	maxActionGroupBytes        = 64
	maxConfirmationTitleBytes  = 120
	maxConfirmationMessageSize = 1024
	maxConfirmationLabelBytes  = 40
	maxAvailabilityReasonBytes = 200
	maxAvailabilityConditions  = 8
	maxConditionFieldKeys      = 8
	maxConditionKeyBytes       = 128
)

func validateActionDescriptor(action *ActionDescriptor) error {
	if err := text(action.ID, true); err != nil {
		return err
	}
	switch action.Scope {
	case ActionScopeInstance, ActionScopeType, ActionScopeConnection, ActionScopePlugin:
	default:
		return invalid("unknown action scope")
	}
	for _, schema := range []*Schema{action.ParamsSchema, action.OutputSchema, action.ProgressSchema} {
		if schema != nil {
			if err := validateActionSchema(*schema); err != nil {
				return err
			}
		}
	}
	if action.ProgressSchema != nil && !action.Streaming {
		return invalid("action progress schema requires streaming")
	}
	if err := validateActionGroup(action.Group); err != nil {
		return err
	}
	if action.Confirmation != nil {
		if err := validateActionConfirmation(*action.Confirmation); err != nil {
			return err
		}
	}
	if action.Availability != nil {
		if action.Scope != ActionScopeInstance {
			return invalid("action availability requires instance scope")
		}
		if err := validateActionAvailability(*action.Availability); err != nil {
			return err
		}
	}
	switch action.Cancellation {
	case "", ActionCancellationStop:
	case ActionCancellationDetach:
		if !action.Streaming {
			return invalid("detach cancellation requires streaming")
		}
	default:
		return invalid("unknown action cancellation")
	}
	if action.DeadlineSeconds > MaxActionDeadlineSeconds {
		return invalid("action deadline exceeds limit")
	}
	return nil
}

func validateActionGroup(group string) error {
	if group == "" {
		return nil
	}
	if len(group) > maxActionGroupBytes {
		return invalid("action group too long")
	}
	for i := range len(group) {
		c := group[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return invalid("action group must be lowercase letters, digits and hyphens")
		}
	}
	return nil
}

func validateBoundedText(s string, minBytes, maxBytes int, what string) error {
	if err := text(s, false); err != nil {
		return err
	}
	if len(s) < minBytes || len(s) > maxBytes {
		return invalid(what + " length out of range")
	}
	return nil
}

func validateActionConfirmation(c ActionConfirmation) error {
	if err := validateBoundedText(c.Title, 1, maxConfirmationTitleBytes, "confirmation title"); err != nil {
		return err
	}
	if err := validateBoundedText(c.Message, 0, maxConfirmationMessageSize, "confirmation message"); err != nil {
		return err
	}
	return validateBoundedText(c.Label, 1, maxConfirmationLabelBytes, "confirmation label")
}

func validateActionAvailability(a ActionAvailability) error {
	if err := text(a.Representation, true); err != nil {
		return err
	}
	if err := validateBoundedText(a.Reason, 1, maxAvailabilityReasonBytes, "availability reason"); err != nil {
		return err
	}
	if len(a.When) < 1 || len(a.When) > maxAvailabilityConditions {
		return invalid("availability conditions out of range")
	}
	for i := range a.When {
		if err := validateActionCondition(&a.When[i]); err != nil {
			return err
		}
	}
	return nil
}

func validateActionCondition(c *ActionCondition) error {
	if len(c.Field) < 1 || len(c.Field) > maxConditionFieldKeys {
		return invalid("availability condition field out of range")
	}
	for _, key := range c.Field {
		if err := validateBoundedText(key, 1, maxConditionKeyBytes, "availability condition key"); err != nil {
			return err
		}
	}
	switch c.Op {
	case ActionConditionEquals, ActionConditionNotEquals:
		if c.Value == nil {
			return invalid("availability condition requires a value")
		}
		switch c.Value.Kind {
		case valueKindNull, valueKindBool, valueKindString, valueKindInt64, valueKindUint64, valueKindDouble:
		default:
			return invalid("availability condition value must be a scalar")
		}
		return ValidateValue(*c.Value)
	case ActionConditionPresent, ActionConditionAbsent:
		if c.Value != nil {
			return invalid("availability condition takes no value")
		}
		return nil
	default:
		return invalid("unknown availability condition operator")
	}
}

func validateActionSchema(schema Schema) error {
	return ValidateSchema(schema)
}

func validateActionProperty(p SchemaProperty, depth int) error {
	if depth > MaxValueDepth {
		return limited("action schema depth limit")
	}
	switch p.Type {
	case SchemaString, SchemaInteger, SchemaNumber, SchemaBoolean, SchemaObject, SchemaArray:
	default:
		return invalid("unknown action schema type")
	}
	if err := validateActionEnum(p); err != nil {
		return err
	}
	if (p.Minimum != nil || p.Maximum != nil) && p.Type != SchemaInteger && p.Type != SchemaNumber {
		return invalid("action schema bounds require numeric type")
	}
	if (p.Properties != nil || p.Required != nil) && p.Type != SchemaObject {
		return invalid("action schema properties require object type")
	}
	if p.Minimum != nil && (math.IsNaN(*p.Minimum) || math.IsInf(*p.Minimum, 0)) {
		return invalid("nonfinite action schema minimum")
	}
	if p.Maximum != nil && (math.IsNaN(*p.Maximum) || math.IsInf(*p.Maximum, 0)) {
		return invalid("nonfinite action schema maximum")
	}
	if p.Minimum != nil && p.Maximum != nil && *p.Minimum > *p.Maximum {
		return invalid("action schema minimum exceeds maximum")
	}
	return validateSchemaObject(p.Properties, p.Required, depth+1)
}

func validateActionEnum(p SchemaProperty) error {
	if p.Enum == nil {
		return nil
	}
	if p.Type != SchemaString {
		return invalid("action schema enum requires string type")
	}
	if len(p.Enum) == 0 {
		return invalid("action schema enum must not be empty")
	}
	seen := make(map[string]bool, len(p.Enum))
	for _, item := range p.Enum {
		if seen[item] {
			return invalid("duplicate action schema enum value")
		}
		seen[item] = true
	}
	return nil
}

func validateActionProperties(properties map[string]SchemaProperty, depth int) error {
	names := make([]string, 0, len(properties))
	for name := range properties {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		p := properties[name]
		if err := text(name, true); err != nil {
			return err
		}
		if err := validateActionProperty(p, depth); err != nil {
			return err
		}
	}
	return nil
}

func validateActionRequired(required []string) error {
	// Required names must be unique even when only one name is supplied.
	seen := make(map[string]bool, len(required))
	for _, name := range required {
		if err := text(name, true); err != nil {
			return err
		}
		if seen[name] {
			return invalid("duplicate action schema required name")
		}
		seen[name] = true
	}
	return nil
}
