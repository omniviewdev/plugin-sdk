package visuals

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

const (
	maxGraphSpine      = 4
	maxGraphGroups     = 2
	maxGraphBoundaries = 3
)

// graphAllRelations is how a lens that filters no relationship is written.
const graphAllRelations = "all"

// GraphLensHint is a plugin preset for the runtime's GraphLens. Spine and
// GroupBy are required arrays: packing without a spine or frames is valid.
type GraphLensHint struct {
	ID           string             `json:"id"`
	Label        string             `json:"label"`
	Spine        []string           `json:"spine"`
	GroupBy      []GraphGroupBy     `json:"groupBy"`
	Boundaries   []GraphGroupBy     `json:"boundaries,omitempty"`
	KeepTogether bool               `json:"keepTogether,omitempty"`
	Lanes        bool               `json:"lanes"`
	Direction    string             `json:"direction"`
	Fold         GraphLensFold      `json:"fold"`
	Relations    GraphLensRelations `json:"relations"`
}

// GraphGroupBy describes one frame or boundary. An empty scope dimension
// selects the full scope and must survive serialization as an empty string.
type GraphGroupBy struct {
	By        string  `json:"by"`
	Dimension *string `json:"dimension,omitempty"`
	Name      string  `json:"name,omitempty"`
	Type      string  `json:"type,omitempty"`
}

// GraphLensFold selects docking and the sibling count that starts a stack.
type GraphLensFold struct {
	Dock    bool `json:"dock"`
	StackAt int  `json:"stackAt"`
}

// GraphLensRelations is the lens's relationship filter. Nil means all; an
// explicit empty list means no relations, not the unrestricted filter.
type GraphLensRelations []string

// MarshalJSON preserves the runtime's "all" or array representation.
func (r GraphLensRelations) MarshalJSON() ([]byte, error) {
	if r == nil {
		return json.Marshal(graphAllRelations)
	}
	return json.Marshal([]string(r))
}

// UnmarshalJSON admits only "all" or an array of relationship types. It refuses
// a text over [MaxGraphBytes] without reading it, and a list of more than 256
// entries without building it.
func (r *GraphLensRelations) UnmarshalJSON(data []byte) error {
	if len(data) > MaxGraphBytes {
		return fmt.Errorf("relations is larger than %d MiB", MaxGraphBytes/mib)
	}
	invalid := errors.New(`relations is "all" or a list of relationship types`)
	if len(data) != 0 && data[0] == '"' {
		var all string
		if err := json.Unmarshal(data, &all); err != nil || all != graphAllRelations {
			return invalid
		}
		*r = nil
		return nil
	}
	if listLongerThan(data, maxGraphRelations) {
		return fmt.Errorf("relations has at most %d relationship types", maxGraphRelations)
	}
	var list []string
	if err := json.Unmarshal(data, &list); err != nil || list == nil {
		return invalid
	}
	*r = list
	return nil
}

// validate checks one lens of a pack.
func (l *GraphLensHint) validate() error {
	if err := validateRuleID(l.ID, false); err != nil {
		return err
	}
	switch l.ID {
	case "ownership", "traffic", "placement", "dependencies":
		return errors.New("id is reserved for a built-in lens")
	}
	if strings.TrimSpace(l.Label) == "" || utf8.RuneCountInString(l.Label) > maxLabelRunes || !plainText(l.Label) {
		return fmt.Errorf("label must have 1 to %d characters without controls", maxLabelRunes)
	}
	if l.Direction != "right" && l.Direction != "down" {
		return errors.New("direction must be right or down")
	}
	if l.Spine == nil || l.GroupBy == nil {
		return errors.New("spine and groupBy must be arrays")
	}
	for i, role := range l.Spine {
		if !graphRole(role) || slices.Contains(l.Spine[:i], role) {
			return fmt.Errorf("spine[%d] must be a distinct graph role", i)
		}
	}
	if err := validateGraphGroups(l.GroupBy, "groupBy"); err != nil {
		return err
	}
	if err := validateGraphGroups(l.Boundaries, "boundaries"); err != nil {
		return err
	}
	return l.Relations.validate()
}

func (r GraphLensRelations) validate() error {
	seen := make(map[string]bool, len(r))
	for i, typ := range r {
		if !resourcev2.RelationshipType(typ).Valid() || seen[typ] {
			return fmt.Errorf("relations[%d] must be a distinct relationship type", i)
		}
		seen[typ] = true
	}
	return nil
}

func validateGraphGroups(groups []GraphGroupBy, field string) error {
	for i := range groups {
		if !groups[i].valid() {
			return fmt.Errorf(
				"%s[%d] must select a scope dimension, fact name, relation type, connection, plugin or kind", field, i)
		}
	}
	return nil
}

func (g *GraphGroupBy) valid() bool {
	switch g.By {
	case "scope":
		return g.Dimension != nil && (*g.Dimension == "" || fieldName(*g.Dimension)) && g.Name == "" && g.Type == ""
	case "fact":
		return factName(g.Name) && g.Dimension == nil && g.Type == ""
	case "relation":
		return resourcev2.RelationshipType(g.Type).Valid() && g.Dimension == nil && g.Name == ""
	case "connection", "plugin", "kind":
		return g.Dimension == nil && g.Name == "" && g.Type == ""
	}
	return false
}
