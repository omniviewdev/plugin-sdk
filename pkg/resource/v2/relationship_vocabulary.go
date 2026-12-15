package resourcev2

import (
	"maps"
	"slices"
	"strings"
)

// MaxRelationshipTypeBytes bounds the name of a relationship: a plugin's own
// <plugin>.<name> is the longest form.
const MaxRelationshipTypeBytes = 64

// Core reports whether t is one of the core relationship types, the constants
// Rel... above.
func (t RelationshipType) Core() bool {
	switch t {
	case RelOwns, RelRunsOn, RelUses, RelExposes, RelManages, RelMemberOf, RelSelects,
		RelSameResource, RelBackedBy, RelAuthenticatesWith, RelIssuedBy:
		return true
	}
	return false
}

// Valid reports whether t belongs to the closed vocabulary: a core type, or a
// plugin's own relation named <plugin>.<name>. Each side of the dot is a
// lower-case word that starts with a letter and may hold digits, with single
// hyphens or underscores between its parts, and the whole name is at most
// MaxRelationshipTypeBytes long. Valid checks the form and nothing else. That the
// prefix is the plugin's own ID is the host's to check.
func (t RelationshipType) Valid() bool {
	if t.Core() {
		return true
	}
	plugin, name, ok := strings.Cut(string(t), ".")
	return ok && len(t) <= MaxRelationshipTypeBytes && relationshipWord(plugin) && relationshipWord(name)
}

// relationshipWord reports whether s is one lower-case word: a letter first,
// then letters and digits, with single hyphens or underscores between them.
func relationshipWord(s string) bool {
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	previous := s[0]
	for i := 1; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case (c == '-' || c == '_') && previous != '-' && previous != '_':
		default:
			return false
		}
		previous = c
	}
	return previous != '-' && previous != '_'
}

// Symmetric reports whether t has no origin and no destination. Only
// RelSameResource is symmetric, so a plugin relation never is.
func (t RelationshipType) Symmetric() bool { return t == RelSameResource }

// HolderDirection is the table of which end records each core relationship. It
// returns the direction a descriptor of t carries when its source is the end
// that records t:
//
//   - RelOwns: EdgeIncoming. The owned resource names its owner, and the owner
//     lists nothing.
//   - RelSameResource: EdgeSymmetric. Either end, so whichever names the other.
//   - Every other core type: EdgeOutgoing. The origin names its target.
//
// It reports false for a plugin relation: its holder is the direction its
// descriptors share, which ValidateRelationshipCatalog requires them to agree on.
func (t RelationshipType) HolderDirection() (EdgeDirection, bool) {
	switch t {
	case RelOwns:
		return EdgeIncoming, true
	case RelSameResource:
		return EdgeSymmetric, true
	case RelRunsOn, RelUses, RelExposes, RelManages, RelMemberOf, RelSelects,
		RelBackedBy, RelAuthenticatesWith, RelIssuedBy:
		return EdgeOutgoing, true
	}
	return EdgeOutgoing, false
}

// HeldBySource reports whether the resource that declares d is the end that
// records the relationship d describes, the one whose body an extractor reads.
// A core relationship is held by the end HolderDirection names. A plugin
// relation is held by its source in every descriptor, since its descriptors
// agree on one direction and that direction is its holder.
func (d RelationshipDescriptor) HeldBySource() bool {
	if holder, core := d.Type.HolderDirection(); core {
		return d.Direction == holder
	}
	return true
}

// validateRelationshipDirection checks a direction against the type it orients:
// only a symmetric type takes EdgeSymmetric, and it takes nothing else.
func validateRelationshipDirection(t RelationshipType, direction EdgeDirection) error {
	switch direction {
	case EdgeOutgoing, EdgeIncoming:
		if t.Symmetric() {
			return invalid("a symmetric relationship takes the symmetric direction")
		}
	case EdgeSymmetric:
		if !t.Symmetric() {
			return invalid("only same_resource is symmetric")
		}
	default:
		return invalid("unknown relationship direction")
	}
	return nil
}

// Valid reports whether m is one of the extractor methods.
func (m ExtractorMethod) Valid() bool {
	switch m {
	case MethodFieldPath, MethodLabelSelector, MethodLabelSelectorObject:
		return true
	}
	return false
}

// ValidateRelationshipCatalog checks the descriptors of every type of a provider
// as one set, keyed by the type that declares them. Each descriptor must be
// valid, and every descriptor of one plugin relation must carry the same
// direction, because a plugin relation takes its holder from its descriptors.
// A provider calls it in tests, and a host calls it where it gathers the
// descriptors of all the types of a plugin. It visits the types in sorted order,
// so the error always names the same relation.
func ValidateRelationshipCatalog(descriptors map[string][]RelationshipDescriptor) error {
	var agreed map[RelationshipType]EdgeDirection
	for _, typ := range slices.Sorted(maps.Keys(descriptors)) {
		for i := range descriptors[typ] {
			d := &descriptors[typ][i]
			if err := validateRelationshipDescriptor(*d); err != nil {
				return err
			}
			if d.Type.Core() {
				continue
			}
			if agreed == nil {
				agreed = make(map[RelationshipType]EdgeDirection)
			}
			if direction, seen := agreed[d.Type]; seen && direction != d.Direction {
				return invalid("descriptors of one plugin relation disagree on direction: " + string(d.Type))
			}
			agreed[d.Type] = d.Direction
		}
	}
	return nil
}
