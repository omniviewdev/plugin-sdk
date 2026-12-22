package visuals

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"
)

// MaxRuleIDBytes bounds a rule's id.
const MaxRuleIDBytes = 128

// Rule bounds. Text bounds count UTF-8 bytes unless noted.
const (
	maxSelectors      = 8
	maxSelectorValues = 32
	maxLabelRunes     = 128
	maxIdentityBytes  = 256
	maxValueBytes     = 256
	maxKeyBytes       = 256
	maxProviderBytes  = 128
	maxTypeBytes      = 256
	maxSafeInteger    = 1<<53 - 1
	userRulePrefix    = "user/"
)

// Tone is a theme color a style tints with.
type Tone string

// The tones the kit draws.
const (
	ToneNeutral Tone = "neutral"
	ToneOrange  Tone = "orange"
	ToneGreen   Tone = "green"
	ToneBlue    Tone = "blue"
	TonePurple  Tone = "purple"
	TonePink    Tone = "pink"
	ToneRed     Tone = "red"
	ToneTeal    Tone = "teal"
)

func validTone(tone Tone) bool {
	switch tone {
	case ToneNeutral, ToneOrange, ToneGreen, ToneBlue, TonePurple, TonePink, ToneRed, ToneTeal:
		return true
	}
	return false
}

// Mode says how the UI draws an asset: a monochrome mask tinted by tone and
// theme, or full-color art.
type Mode string

// The asset modes.
const (
	ModeMask  Mode = "mask"
	ModeImage Mode = "image"
)

// Style is what a rule or type default sets: a kit glyph, an asset, a tone and
// an identity, each resolved independently by precedence.
type Style struct {
	Icon     string `json:"icon,omitempty"`
	Asset    string `json:"asset,omitempty"`
	Tone     Tone   `json:"tone,omitempty"`
	Identity string `json:"identity,omitempty"`
}

// Empty reports a style that sets nothing.
func (s Style) Empty() bool { return s.Icon == "" && s.Asset == "" && s.Tone == "" && s.Identity == "" }

// PluginTarget names the plugin whose connections or folders a rule targets.
type PluginTarget struct {
	Plugin string `json:"plugin"`
}

// Target selects what a rule applies to: resources of one provider whose type is
// exact, matches "<prefix>/*" or is any ("*"); or one plugin's connections or
// folders. Exactly one form is set.
type Target struct {
	Provider   string        `json:"provider,omitempty"`
	Type       string        `json:"type,omitempty"`
	Connection *PluginTarget `json:"connection,omitempty"`
	Folder     *PluginTarget `json:"folder,omitempty"`
}

// TargetKind is the form a target takes.
type TargetKind uint8

// The target forms.
const (
	TargetResource TargetKind = iota + 1
	TargetConnection
	TargetFolder
)

// Op is a selector operation.
type Op string

// The selector operations. There are no expressions and no regular expressions.
const (
	OpEq      Op = "eq"
	OpIn      Op = "in"
	OpPresent Op = "present"
)

// Selector tests one fact. A keyed test reads one key of a stringMap fact;
// eq and in on a strings fact test any element. A rule's selectors all hold.
type Selector struct {
	Field  string   `json:"field"`
	Key    string   `json:"key,omitempty"`
	Op     Op       `json:"op"`
	Value  *Scalar  `json:"value,omitempty"`
	Values []Scalar `json:"values,omitempty"`
}

// Rule maps the entities its target and selectors match to a style. A rule with
// Part applies to the parts of that category instead of the entity.
type Rule struct {
	ID        string     `json:"id"`
	Label     string     `json:"label,omitempty"`
	Enabled   *bool      `json:"enabled,omitempty"`
	Target    Target     `json:"target"`
	When      []Selector `json:"when,omitempty"`
	Part      string     `json:"part,omitempty"`
	Style     Style      `json:"style"`
	Propagate *bool      `json:"propagate,omitempty"`
	Order     int64      `json:"order,omitempty"`
}

// IsEnabled reports whether the rule applies: it does unless Enabled says no.
func (r *Rule) IsEnabled() bool { return r.Enabled == nil || *r.Enabled }

// RuleContext is what validation needs beyond the rule.
type RuleContext struct {
	// User says that a person wrote the rule: its id starts with "user/" and
	// its asset is the id of an uploaded image. Otherwise a pack declares it.
	User bool
	// Assets are the assets of the pack that declares the rule.
	Assets map[string]Mode
}

// ValidateRule checks one rule against the language.
func ValidateRule(rule Rule, context RuleContext) error {
	return validateRule(&rule, context)
}

func validateRule(rule *Rule, context RuleContext) error {
	if err := validateRuleID(rule.ID, context.User); err != nil {
		return err
	}
	if utf8.RuneCountInString(rule.Label) > maxLabelRunes || !plainText(rule.Label) {
		return fmt.Errorf("the label is longer than %d characters or has control characters", maxLabelRunes)
	}
	kind, err := validateTarget(rule.Target)
	if err != nil {
		return err
	}
	if len(rule.When) > maxSelectors {
		return fmt.Errorf("a rule has at most %d conditions", maxSelectors)
	}
	for i := range rule.When {
		if err = validateSelector(&rule.When[i]); err != nil {
			return fmt.Errorf("condition %d: %w", i+1, err)
		}
	}
	if rule.Part != "" && (kind != TargetResource || !factName(rule.Part)) {
		return errors.New("a part is a category name of a resource rule")
	}
	if rule.Propagate != nil && (kind != TargetResource || rule.Part != "") {
		return errors.New("only resource rules propagate to the resources they control")
	}
	if rule.Order < -maxSafeInteger || rule.Order > maxSafeInteger {
		return errors.New("the order is out of range")
	}
	return validateStyle(rule.Style, context)
}

// validateRuleID admits "user/<id text>" for a user rule and id text for a
// pack rule.
func validateRuleID(id string, user bool) error {
	if user {
		rest, ok := strings.CutPrefix(id, userRulePrefix)
		if !ok || rest == "" || len(id) > MaxRuleIDBytes || !idText(rest) {
			return errors.New(`the id is not "user/" followed by letters, digits and . _ : / -`)
		}
		return nil
	}
	if id == "" || len(id) > MaxRuleIDBytes || !idText(id) {
		return errors.New("the id is not 1 to 128 letters, digits and . _ : / -")
	}
	return nil
}

func validateTarget(target Target) (TargetKind, error) {
	forms := 0
	var kind TargetKind
	if target.Provider != "" || target.Type != "" {
		forms, kind = forms+1, TargetResource
	}
	if target.Connection != nil {
		forms, kind = forms+1, TargetConnection
	}
	if target.Folder != nil {
		forms, kind = forms+1, TargetFolder
	}
	if forms != 1 {
		return 0, errors.New("the target is one of {provider, type}, {connection: {plugin}} or {folder: {plugin}}")
	}
	switch kind {
	case TargetConnection:
		if !pluginID(target.Connection.Plugin) {
			return 0, errors.New("the target's plugin is not a plugin id")
		}
	case TargetFolder:
		if !pluginID(target.Folder.Plugin) {
			return 0, errors.New("the target's plugin is not a plugin id")
		}
	case TargetResource:
		if target.Provider == "" || len(target.Provider) > maxProviderBytes || !plainText(target.Provider) {
			return 0, errors.New("the target's provider is missing or invalid")
		}
		if !typePattern(target.Type) {
			return 0, errors.New(`the target's type is an exact type, "<prefix>/*" or "*"`)
		}
	}
	return kind, nil
}

// typePattern admits an exact type, a "<prefix>/*" glob or "*".
func typePattern(pattern string) bool {
	if pattern == "*" {
		return true
	}
	if pattern == "" || len(pattern) > maxTypeBytes || !plainText(pattern) {
		return false
	}
	if prefix, glob := strings.CutSuffix(pattern, "/*"); glob {
		return prefix != "" && !strings.Contains(prefix, "*")
	}
	return !strings.Contains(pattern, "*")
}

func validateSelector(selector *Selector) error {
	if !fieldName(selector.Field) {
		return errors.New("the field is not a fact name")
	}
	if selector.Key != "" && (len(selector.Key) > maxKeyBytes || !plainText(selector.Key)) {
		return errors.New("the key is longer than 256 bytes or has control characters")
	}
	switch selector.Op {
	case OpPresent:
		if selector.Value != nil || selector.Values != nil {
			return errors.New("present takes no value")
		}
	case OpEq:
		if selector.Value == nil || selector.Values != nil {
			return errors.New("eq takes one value")
		}
		return validateScalar(*selector.Value)
	case OpIn:
		if selector.Value != nil {
			return fmt.Errorf("in takes 1 to %d values", maxSelectorValues)
		}
		return validateInValues(selector.Values)
	default:
		return errors.New("the operation is eq, in or present")
	}
	return nil
}

// validateInValues admits 1 to maxSelectorValues valid values of one type.
func validateInValues(values []Scalar) error {
	if len(values) == 0 || len(values) > maxSelectorValues {
		return fmt.Errorf("in takes 1 to %d values", maxSelectorValues)
	}
	for _, value := range values {
		if value.kind != values[0].kind {
			return errors.New("the values of in have one type")
		}
		if err := validateScalar(value); err != nil {
			return err
		}
	}
	return nil
}

func validateScalar(value Scalar) error {
	switch value.kind {
	case ScalarString:
		if len(value.text) > maxValueBytes || !utf8.ValidString(value.text) {
			return errors.New("a text value is longer than 256 bytes or is not UTF-8")
		}
	case ScalarNumber:
		if math.IsNaN(value.num) || math.IsInf(value.num, 0) {
			return errors.New("a number is not finite")
		}
	case ScalarBool:
	default:
		return errors.New("a value is a string, a number or a boolean")
	}
	return nil
}

func validateStyle(style Style, context RuleContext) error {
	if style.Empty() {
		return errors.New("the style sets no icon, asset, tone or identity")
	}
	if style.Icon != "" && !iconName(style.Icon) {
		return errors.New("the icon is not a glyph name")
	}
	if style.Asset != "" {
		if context.User {
			if !uploadedImageID(style.Asset) {
				return errors.New("the asset is not an uploaded image id")
			}
		} else if _, ok := context.Assets[style.Asset]; !ok {
			return fmt.Errorf("the asset %q is not declared by the pack", echo(style.Asset))
		}
	}
	if style.Tone != "" && !validTone(style.Tone) {
		return errors.New("the tone is not one of neutral, orange, green, blue, purple, pink, red, teal")
	}
	if len(style.Identity) > maxIdentityBytes || !plainText(style.Identity) {
		return errors.New("the identity is longer than 256 bytes or has control characters")
	}
	return nil
}
