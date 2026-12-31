package visuals

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
	"github.com/omniviewdev/plugin-sdk/pkg/typeselect"
)

// MaxGraphBytes bounds the text of one graph section. It is the bound of a
// whole pack file, so no section of a pack that a host loads is larger.
const MaxGraphBytes = MaxRuleBytes

const (
	maxGraphRelations = 256
	maxGraphTypes     = maxPackTypes
	maxGraphLenses    = 8
	maxGraphChips     = 4
	maxGraphFacts     = 14
	maxGraphTier      = 15
	maxGraphLineTypes = 16
	minGraphFold      = 2
	maxGraphFold      = 50
	maxGraphWarnings  = 32
	maxGraphDepth     = 6 // graph.types[].when[].values[]
)

// The members of a graph section that are named more than once here.
const (
	graphTypesKey  = "types"
	graphLensesKey = "lenses"
	graphFoldKey   = "fold"
)

// The ends of a relationship.
const (
	graphSource = "source"
	graphTarget = "target"
)

// GraphHints is the data a visual pack contributes to the graph. Declaration
// order determines which facts are requested first. Treat loaded hints as immutable.
type GraphHints struct {
	Relations []GraphRelationHint `json:"relations,omitempty"`
	Types     []GraphTypeHint     `json:"types,omitempty"`
	Lenses    []GraphLensHint     `json:"lenses,omitempty"`
}

// GraphRelationHint sets the drawing role and order of a plugin's own relation.
type GraphRelationHint struct {
	Type  string `json:"type"`
	Role  string `json:"role"`
	First string `json:"first"`
}

// GraphTypeHint applies when all its selectors match a recorded observation.
// A missing tier leaves the rank alone; an explicit zero requests the first tier.
type GraphTypeHint struct {
	Target  Target          `json:"target"`
	When    []Selector      `json:"when,omitempty"`
	Tier    *int            `json:"tier,omitempty"`
	Fold    *GraphFoldHint  `json:"fold,omitempty"`
	Form    string          `json:"form,omitempty"`
	GroupBy *GraphFactHint  `json:"groupBy,omitempty"`
	Chips   []GraphChipHint `json:"chips,omitempty"`
	Line    *GraphLineHint  `json:"line,omitempty"`

	// Missing draws what the resource names and nothing answers.
	Missing *GraphMissingHint `json:"missing,omitempty"`
}

// cut is how many more bytes the hint encodes to than what is held of it. A
// value too long to keep is cut as it is decoded, and the budget of a type's
// style still counts it whole.
func (t *GraphTypeHint) cut() int {
	size := 0
	for i := range t.When {
		if value := t.When[i].Value; value != nil {
			size += value.cut
		}
		for _, value := range t.When[i].Values {
			size += value.cut
		}
	}
	return size
}

// GraphFoldHint sets the minimum sibling count for a stack.
type GraphFoldHint struct {
	AtLeast int `json:"atLeast"`
}

// GraphFactHint names a recorded grouping fact.
type GraphFactHint struct {
	Fact string `json:"fact"`
}

// GraphChipHint displays a fact in a registered unit, or a duration in
// milliseconds. AttentionAbove compares the unformatted number, including zero.
type GraphChipHint struct {
	Fact           string   `json:"fact"`
	Format         string   `json:"format,omitempty"`
	AttentionAbove *float64 `json:"attentionAbove,omitempty"`
}

// GraphLineHint colors the lines that begin at the resource and says what the
// color means. Relations limits it to those relationship types; without it, the
// hint is for every line that begins there.
type GraphLineHint struct {
	Tone      Tone     `json:"tone"`
	Label     string   `json:"label"`
	Relations []string `json:"relations,omitempty"`
}

// GraphMissingHint names something that the resource leads to by a fact of the
// resource itself. A host that has listed all of Types, resource types of the
// target's provider, and has no line of one of Relations that begins at the
// resource and ends at one of Types, may draw a card for it: the fact is its
// name and Label its kind. The host claims nothing more than that it has none.
type GraphMissingHint struct {
	Fact      string   `json:"fact"`
	Label     string   `json:"label"`
	Relations []string `json:"relations"`
	Types     []string `json:"types"`
}

// GraphHintError can be shown by plugin verification without disclosing the
// file name, unknown JSON keys, selector values or other pack contents. One
// refusal names a resource type whose style is over its bound, quoted and cut
// when it is long.
type GraphHintError struct {
	message string
}

func (e *GraphHintError) Error() string { return e.message }

func graphErrorf(format string, args ...any) error {
	return &GraphHintError{message: fmt.Sprintf(format, args...)}
}

// DecodeGraphHints decodes and checks the graph member of a pack of plugin. It
// returns the hints and a warning for each tier or fold it moved into range.
// Every error is a [*GraphHintError].
//
// It refuses a text over [MaxGraphBytes] without reading it, and counts every
// list before it builds it. The limits that the packs of one plugin share are
// [GraphBudget]'s.
func DecodeGraphHints(plugin string, data []byte) (*GraphHints, []string, error) {
	var section GraphSection
	if err := section.UnmarshalJSON(data); err != nil {
		return nil, nil, err
	}
	warnings, err := section.hints.validate(plugin)
	if err != nil {
		return nil, nil, err
	}
	return section.hints, warnings, nil
}

// GraphSection is the graph member of a [Document]. A value field on the
// document distinguishes absence from an explicit null or a second graph
// section. Only this section is stricter.
type GraphSection struct {
	hints *GraphHints
}

// UnmarshalJSON decodes the section and checks its form, within the bounds of
// [DecodeGraphHints]. It decodes a string whole, but for a selector value,
// which is cut and remembers its size. No string is larger than the section,
// which is already in memory and at most [MaxGraphBytes], so nothing is
// amplified, and the style budget needs the size of each.
func (s *GraphSection) UnmarshalJSON(data []byte) error {
	if s.hints != nil {
		return graphErrorf("graph is declared twice")
	}
	if len(data) > MaxGraphBytes {
		return graphErrorf("graph: the section is larger than %d MiB", MaxGraphBytes/mib)
	}
	if !utf8.Valid(data) {
		return graphErrorf("graph must be UTF-8")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := checkGraphValue(decoder, "graph", 0); err != nil {
		return err
	}
	var hints GraphHints
	if err := strictDecode(data, &hints); err != nil {
		var kind *json.UnmarshalTypeError
		if errors.As(err, &kind) && kind.Field != "" {
			return graphErrorf("graph: %s has the wrong type or a number out of range", kind.Field)
		}
		return graphErrorf("graph: unknown field or invalid value; check the graph schema")
	}
	s.hints = &hints
	return nil
}

// checkGraphValue bounds lists before the typed slices are allocated.
// encoding/json otherwise accepts nulls, duplicate keys and case-insensitive
// matches for struct fields.
func checkGraphValue(decoder *json.Decoder, field string, depth int) error {
	if depth > maxGraphDepth {
		return graphErrorf("graph: unexpected nesting")
	}
	token, err := decoder.Token()
	if err != nil || token == nil {
		return graphErrorf("graph: %s requires a non-null value", field)
	}
	switch token {
	case json.Delim('{'):
		err = checkGraphObject(decoder, field, depth)
	case json.Delim('['):
		err = checkGraphList(decoder, field, depth)
	case "":
		return checkGraphEmptyText(field)
	default:
		return nil
	}
	if err != nil {
		return err
	}
	if _, err = decoder.Token(); err != nil {
		return graphErrorf("graph: incomplete %s", field)
	}
	return nil
}

func checkGraphEmptyText(field string) error {
	switch field {
	case "form", "format", "key", "name", "type":
		return graphErrorf("graph: %s must not be empty", field)
	}
	return nil
}

func checkGraphList(decoder *json.Decoder, field string, depth int) error {
	limit := graphListLimit(field)
	for i := 0; decoder.More(); i++ {
		if i >= limit {
			return graphErrorf("graph: %s allows at most %d entries", field, limit)
		}
		if err := checkGraphValue(decoder, field, depth+1); err != nil {
			return err
		}
	}
	return nil
}

func graphListLimit(field string) int {
	switch field {
	case graphTypesKey:
		return maxGraphTypes
	case graphLensesKey:
		return maxGraphLenses
	case "relations":
		return maxGraphRelations
	case "when":
		return maxSelectors
	case "values":
		return maxSelectorValues
	case "chips":
		return maxGraphChips
	case "spine":
		return maxGraphSpine
	case "groupBy":
		return maxGraphGroups
	case "boundaries":
		return maxGraphBoundaries
	}
	return 0
}

func graphMember(field string) bool {
	switch field {
	case "type", "role", "first", graphTarget, "provider", "field", "key", "op", "value",
		"tier", graphFoldKey, "atLeast", "form", "fact", "format", "attentionAbove",
		"id", "label", "keepTogether", "lanes", "direction", "dock", "stackAt",
		"by", "dimension", "name", "line", "tone", "missing":
		return true
	}
	return graphListLimit(field) != 0
}

func checkGraphObject(decoder *json.Decoder, field string, depth int) error {
	seen := make(map[string]bool)
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok || !graphMember(key) {
			return graphErrorf("graph: unknown field in %s", field)
		}
		if seen[key] {
			return graphErrorf("graph: duplicate %s field in %s", key, field)
		}
		seen[key] = true
		if err = checkGraphValue(decoder, key, depth+1); err != nil {
			return err
		}
	}
	return checkGraphRequired(field, seen)
}

// checkGraphRequired names the members that otherwise have valid zero values.
// In particular, an omitted relationship filter must not silently become "all".
func checkGraphRequired(field string, seen map[string]bool) error {
	switch field {
	case graphLensesKey:
		if !seen["lanes"] || !seen[graphFoldKey] || !seen["relations"] {
			return graphErrorf("graph.lenses: lanes, fold and relations are required")
		}
	case graphFoldKey:
		if !seen["atLeast"] && (!seen["dock"] || !seen["stackAt"]) {
			return graphErrorf("graph: fold requires atLeast on a type or dock and stackAt on a lens")
		}
	}
	return nil
}

type graphWarnings []string

func (w *graphWarnings) clamp(section string, index int, field string, value *int, low, high int) {
	if value == nil || (*value >= low && *value <= high) {
		return
	}
	*value = min(high, max(low, *value))
	switch {
	case len(*w) < maxGraphWarnings:
		*w = append(*w, fmt.Sprintf("graph.%s[%d].%s clamped to %d; use an integer from %d to %d",
			section, index, field, *value, low, high))
	case len(*w) == maxGraphWarnings:
		*w = append(*w, "Additional graph hints were clamped; check the remaining tier and fold values.")
	}
}

// validate checks the hints of a pack of plugin and moves tiers and folds into
// their ranges.
func (h *GraphHints) validate(plugin string) (graphWarnings, error) {
	if h == nil {
		return nil, nil
	}
	var budget GraphBudget
	if err := budget.Add(h); err != nil {
		return nil, err
	}
	for i := range h.Relations {
		if err := h.Relations[i].validate(plugin); err != nil {
			return nil, graphErrorf("graph.relations[%d]: %s", i, err.Error())
		}
	}
	var warnings graphWarnings
	if err := h.validateTypes(plugin, &warnings); err != nil {
		return nil, err
	}
	for i := range h.Lenses {
		lens := &h.Lenses[i]
		if err := lens.validate(); err != nil {
			return nil, graphErrorf("graph.lenses[%d]: %s", i, err.Error())
		}
		warnings.clamp(graphLensesKey, i, "fold.stackAt", &lens.Fold.StackAt, minGraphFold, maxGraphFold)
	}
	return warnings, nil
}

func (h *GraphHints) validateTypes(plugin string, warnings *graphWarnings) error {
	facts := make(map[string]bool)
	for i := range h.Types {
		hint := &h.Types[i]
		if err := hint.validate(plugin, facts); err != nil {
			return graphErrorf("graph.types[%d]: %s", i, err.Error())
		}
		warnings.clamp(graphTypesKey, i, "tier", hint.Tier, 0, maxGraphTier)
		if hint.Fold != nil {
			warnings.clamp(graphTypesKey, i, "fold.atLeast", &hint.Fold.AtLeast, minGraphFold, maxGraphFold)
		}
	}
	return nil
}

func (r *GraphRelationHint) validate(plugin string) error {
	typ := resourcev2.RelationshipType(r.Type)
	owner, _, _ := strings.Cut(r.Type, ".")
	switch {
	case typ.Core():
		return errors.New("a core relation cannot be overridden")
	case !typ.Valid() || owner != plugin:
		return errors.New("type must be this plugin's own <plugin>.<name> relation")
	case !graphRole(r.Role):
		return errors.New("role must be hierarchy, flow, placement or reference")
	case r.First != graphSource && r.First != graphTarget:
		return errors.New("first must be source or target")
	}
	return nil
}

func graphRole(role string) bool {
	switch role {
	case "hierarchy", "flow", "placement", "reference":
		return true
	}
	return false
}

// validate checks one type hint; facts collects the chip facts of the pack.
func (t *GraphTypeHint) validate(plugin string, facts map[string]bool) error {
	if kind, err := validateTarget(t.Target); err != nil || kind != TargetResource {
		return errors.New("target must be a valid resource {provider, type}")
	}
	if err := t.validateWhen(plugin); err != nil {
		return err
	}
	if t.Form != "" && t.Form != "card" && t.Form != "dot" {
		return errors.New("form must be card or dot")
	}
	if t.GroupBy != nil && !factName(t.GroupBy.Fact) {
		return errors.New("groupBy.fact must be a recorded fact name")
	}
	if t.Tier == nil && t.Fold == nil && t.Form == "" && t.GroupBy == nil && len(t.Chips) == 0 &&
		t.Line == nil && t.Missing == nil {
		return errors.New("declare at least one of tier, fold, form, groupBy, chips, line or missing")
	}
	if t.Line != nil {
		if err := t.Line.validate(); err != nil {
			return fmt.Errorf("line: %w", err)
		}
	}
	if t.Missing != nil {
		if err := t.Missing.validate(); err != nil {
			return fmt.Errorf("missing: %w", err)
		}
	}
	for i := range t.Chips {
		if err := t.Chips[i].validate(); err != nil {
			return fmt.Errorf("chips[%d]: %w", i, err)
		}
		facts[t.Chips[i].Fact] = true
		if len(facts) > maxGraphFacts {
			return fmt.Errorf("at most %d distinct chip facts per pack", maxGraphFacts)
		}
	}
	return nil
}

func (t *GraphTypeHint) validateWhen(plugin string) error {
	if len(t.When) > maxSelectors {
		return fmt.Errorf("when allows at most %d selectors", maxSelectors)
	}
	permitted := t.Target.Provider == plugin
	for i := range t.When {
		sel := &t.When[i]
		if err := validateSelector(sel); err != nil {
			return fmt.Errorf("when[%d]: %w", i, err)
		}
		// Each pack operation requires the field to exist. Only the field
		// itself, never a key or value on another fact, can grant access.
		if suffix, ok := strings.CutPrefix(sel.Field, plugin+"."); ok && factName(sel.Field) && factName(suffix) {
			permitted = true
		}
	}
	if !permitted {
		return errors.New("a foreign target requires a when selector on a fact named <plugin>.<fact>")
	}
	return nil
}

func (l *GraphLineHint) validate() error {
	if !validTone(l.Tone) {
		return errors.New("tone must be a tone of the kit")
	}
	if err := validateMeaning(l.Label); err != nil {
		return err
	}
	if l.Relations == nil {
		return nil
	}
	return validateRelations(l.Relations)
}

func (m *GraphMissingHint) validate() error {
	if !factName(m.Fact) {
		return errors.New("fact must be a recorded fact name")
	}
	if err := validateMeaning(m.Label); err != nil {
		return err
	}
	if err := validateRelations(m.Relations); err != nil {
		return err
	}
	if len(m.Types) == 0 || len(m.Types) > maxGraphLineTypes {
		return fmt.Errorf("types must name 1 to %d resource types", maxGraphLineTypes)
	}
	for i, typ := range m.Types {
		if !typeselect.Valid(typ) || wildcardTarget(typ) || slices.Contains(m.Types[:i], typ) {
			return fmt.Errorf("types[%d] must be a distinct resource type without a wildcard", i)
		}
	}
	return nil
}

func validateMeaning(label string) error {
	if strings.TrimSpace(label) == "" || utf8.RuneCountInString(label) > maxLabelRunes ||
		strings.ContainsFunc(label, invisible) {
		return fmt.Errorf("label must have 1 to %d visible characters", maxLabelRunes)
	}
	return nil
}

func validateRelations(relations []string) error {
	if len(relations) == 0 || len(relations) > maxGraphLineTypes {
		return fmt.Errorf("relations must name 1 to %d relationship types", maxGraphLineTypes)
	}
	for i, typ := range relations {
		if !resourcev2.RelationshipType(typ).Valid() || slices.Contains(relations[:i], typ) {
			return fmt.Errorf("relations[%d] must be a distinct relationship type", i)
		}
	}
	return nil
}

// invisible reports a character that is drawn as nothing or changes how its neighbors read: a control, a format
// character (a zero width space, a change of direction), or a line or paragraph separator.
func invisible(r rune) bool {
	return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp)
}

func (c *GraphChipHint) validate() error {
	switch {
	case !factName(c.Fact):
		return errors.New("fact must be a recorded fact name")
	case c.Format != "" && c.Format != "duration" && !unit.Valid(unit.ID(c.Format)):
		return errors.New("format must be a registered unit or duration")
	case c.AttentionAbove != nil && (math.IsNaN(*c.AttentionAbove) || math.IsInf(*c.AttentionAbove, 0)):
		return errors.New("attentionAbove must be a finite number")
	}
	return nil
}
