package resourcev2

import (
	"encoding/json"
	"math"
)

// FactKind names the value shape of a derived fact.
type FactKind string

const (
	FactKindString    FactKind = "string"
	FactKindStrings   FactKind = "strings"
	FactKindStringMap FactKind = "stringMap"
	FactKindBool      FactKind = "bool"
	FactKindNumber    FactKind = "number"
)

// Link relations with a meaning shared by every provider. A link may carry any
// relation of the vocabulary, a plugin's own included (see RelationshipType);
// every relation a type emits is declared in ResourceType.Links.
const (
	// LinkRelationOwns is RelOwns. An owned object carries it with EdgeIncoming,
	// pointing at its single controlling owner; UID carries the owner's
	// incarnation.
	LinkRelationOwns = string(RelOwns)
	// LinkRelationMemberOf is RelMemberOf. A release (or another grouping
	// object) carries it with EdgeIncoming, pointing at each object it rendered.
	LinkRelationMemberOf = string(RelMemberOf)
)

// Derived-fact bounds. Text bounds count UTF-8 bytes.
const (
	MaxFactFields      = 64   // declared facts per resource type
	MaxLinkRelations   = 8    // declared link relations per resource type
	MaxDerivedFacts    = 64   // facts per entity, part or link
	MaxDerivedParts    = 64   // parts per observation
	MaxDerivedLinks    = 4096 // links per observation (release membership)
	MaxFactNameBytes   = 64
	MaxFactTextBytes   = 256 // each string, list item, map key and map value; part names; link UIDs
	MaxFactListItems   = 64
	MaxFactMapEntries  = 64
	maxFactDescription = 1024
	MaxDerivedBytes    = 1 << 20 // encoded bytes of one record's or observation's derived facts
	MaxDerivedNodes    = 1 << 16 // protobuf messages of one record's or observation's derived facts
)

// FactField declares one derived fact a provider may emit for a resource type:
// on the entity, on its parts or on its links. Name matches
// [a-z][a-zA-Z0-9.]{0,63}. The host derives name, type, labels and one fact per
// identity or query dimension (such as namespace) for every observation, and
// the name of every part, so a provider never declares or emits those names.
type FactField struct {
	Name        string   `json:"name"`
	Kind        FactKind `json:"kind"`
	Description string   `json:"description,omitempty"`
	// Track optionally says what a host that keeps resource history does with
	// the fact: FactTrackChanges, FactTrackLatest or FactTrackNone. Empty is the
	// default, FactTrackLatest. A plugin sends it only to a host that announced
	// FeatureHistoryDeclarations.
	Track FactTrack `json:"track,omitempty"`
}

// FactValue holds exactly one value. A non-nil empty Strings or StringMap is a
// set value. JSON encodes the value itself: a string, an array of strings, an
// object of strings, a boolean or a number.
type FactValue struct {
	String    *string
	Strings   []string
	StringMap map[string]string
	Bool      *bool
	Number    *float64
}

// StringFact returns a string fact value.
func StringFact(value string) FactValue { return FactValue{String: &value} }

// StringsFact returns a string-list fact value; nil means an empty list.
func StringsFact(values []string) FactValue {
	if values == nil {
		values = []string{}
	}
	return FactValue{Strings: values}
}

// StringMapFact returns a string-map fact value; nil means an empty map.
func StringMapFact(values map[string]string) FactValue {
	if values == nil {
		values = map[string]string{}
	}
	return FactValue{StringMap: values}
}

// BoolFact returns a boolean fact value.
func BoolFact(value bool) FactValue { return FactValue{Bool: &value} }

// NumberFact returns a numeric fact value.
func NumberFact(value float64) FactValue { return FactValue{Number: &value} }

// Kind reports the kind of the value, or "" unless exactly one value is set.
func (v FactValue) Kind() FactKind {
	var kind FactKind
	set := 0
	if v.String != nil {
		kind, set = FactKindString, set+1
	}
	if v.Strings != nil {
		kind, set = FactKindStrings, set+1
	}
	if v.StringMap != nil {
		kind, set = FactKindStringMap, set+1
	}
	if v.Bool != nil {
		kind, set = FactKindBool, set+1
	}
	if v.Number != nil {
		kind, set = FactKindNumber, set+1
	}
	if set != 1 {
		return ""
	}
	return kind
}

// MarshalJSON encodes the set value as a plain JSON value.
func (v FactValue) MarshalJSON() ([]byte, error) {
	if err := validateFactValue(v); err != nil {
		return nil, err
	}
	switch v.Kind() {
	case FactKindString:
		return json.Marshal(*v.String)
	case FactKindStrings:
		return json.Marshal(v.Strings)
	case FactKindStringMap:
		return json.Marshal(v.StringMap)
	case FactKindBool:
		return json.Marshal(*v.Bool)
	default:
		return json.Marshal(*v.Number)
	}
}

// UnmarshalJSON decodes a plain JSON value, selecting the kind from its JSON type.
func (v *FactValue) UnmarshalJSON(data []byte) error {
	if len(data) == 0 {
		return invalid("missing fact value")
	}
	var out FactValue
	var err error
	switch data[0] {
	case '"':
		var s string
		err = json.Unmarshal(data, &s)
		out.String = &s
	case '[':
		var items []*string
		if err = json.Unmarshal(data, &items); err == nil {
			out.Strings = make([]string, len(items))
			for i, item := range items {
				if item == nil {
					return invalid("fact list item must not be null")
				}
				out.Strings[i] = *item
			}
		}
	case '{':
		var entries map[string]*string
		if err = json.Unmarshal(data, &entries); err == nil {
			out.StringMap = make(map[string]string, len(entries))
			for key, value := range entries {
				if value == nil {
					return invalid("fact map value must not be null")
				}
				out.StringMap[key] = *value
			}
		}
	case 't', 'f':
		var b bool
		err = json.Unmarshal(data, &b)
		out.Bool = &b
	case 'n':
		return invalid("fact value must not be null")
	default:
		var n float64
		err = json.Unmarshal(data, &n)
		out.Number = &n
	}
	if err != nil {
		return invalid("invalid fact value JSON")
	}
	if err = validateFactValue(out); err != nil {
		return err
	}
	*v = out
	return nil
}

// DerivedPart is a named part of an observed object, such as one container
// of a Pod. Category uses the fact-name syntax; (Category, Name) is unique.
type DerivedPart struct {
	Category string               `json:"category"`
	Name     string               `json:"name"`
	Facts    map[string]FactValue `json:"facts,omitempty"`
}

// DerivedLink relates the observed object to another resource. The observed
// object holds the link, and Direction says which end of the relationship it is:
// EdgeOutgoing when it is the origin, EdgeIncoming when it is the destination,
// and EdgeSymmetric for RelSameResource alone. Relation is a relationship of the
// vocabulary (see RelationshipType). UID is the target's incarnation when known;
// when Target also carries an incarnation the two must agree. Consumers treat
// links as a set.
type DerivedLink struct {
	Relation  string               `json:"relation"`
	Direction EdgeDirection        `json:"direction,omitempty"`
	Target    ResourceReference    `json:"target"`
	UID       string               `json:"uid,omitempty"`
	Facts     map[string]FactValue `json:"facts,omitempty"`
}

// DerivedFacts is what a provider derived from the native object while it
// built the observation. Facts, part facts and link facts share one namespace,
// declared by the type's ResourceType.Facts with one kind per name.
type DerivedFacts struct {
	Facts map[string]FactValue `json:"facts,omitempty"`
	Parts []DerivedPart        `json:"parts,omitempty"`
	Links []DerivedLink        `json:"links,omitempty"`
}

func (d *DerivedFacts) empty() bool {
	return len(d.Facts) == 0 && len(d.Parts) == 0 && len(d.Links) == 0
}

// FactExtractor derives facts from a provider's native object N while the
// provider builds that object's observation, so facts come from the object
// already in memory and nothing reads the record a second time. Fields
// declares every fact name Extract may emit, on the entity, its parts and its
// links; publish it as ResourceType.Facts of each type the extractor serves.
// Extract must not retain native.
type FactExtractor[N any] interface {
	Fields() []FactField
	Extract(native N, derived *DerivedFacts)
}

// Derive runs extractor over native and returns the value for
// SourceObservation.Derived: nil when the extractor derived nothing.
func Derive[N any](extractor FactExtractor[N], native N) *DerivedFacts {
	derived := new(DerivedFacts)
	extractor.Extract(native, derived)
	if derived.empty() {
		return nil
	}
	return derived
}

// ValidateDerivedFacts checks bounds, that every entity, part and link fact is
// declared in descriptor.Facts with the same kind, and that every link relation
// is declared in descriptor.Links. Providers call it in tests; at runtime the
// SDK and the host drop a Derived that fails it and keep the observation.
func ValidateDerivedFacts(descriptor ResourceType, derived DerivedFacts) error {
	if err := validateDerivedFacts(derived); err != nil {
		return err
	}
	if err := declaredFacts(descriptor.Facts, derived.Facts); err != nil {
		return err
	}
	for i := range derived.Parts {
		if err := declaredFacts(descriptor.Facts, derived.Parts[i].Facts); err != nil {
			return err
		}
	}
	for i := range derived.Links {
		link := &derived.Links[i]
		declared := false
		for _, relation := range descriptor.Links {
			if relation == link.Relation {
				declared = true
				break
			}
		}
		if !declared {
			return invalid("derived link relation is not declared: " + link.Relation)
		}
		if err := declaredFacts(descriptor.Facts, link.Facts); err != nil {
			return err
		}
	}
	return nil
}

// ValidateDerivedFactsOf is ValidateDerivedFacts for the derived facts of the
// object at address. It also refuses a link whose target names another provider
// than the object does: a plugin never names another plugin, and what resources of
// two plugins have in common is joined by a key (package link). At runtime the SDK
// and the host drop a Derived that fails it and keep the observation.
func ValidateDerivedFactsOf(address ResourceAddress, descriptor ResourceType, derived DerivedFacts) error {
	if err := ValidateDerivedFacts(descriptor, derived); err != nil {
		return err
	}
	for i := range derived.Links {
		if derived.Links[i].Target.Address.Provider != address.Provider {
			return invalid("derived link target names another provider: " + derived.Links[i].Relation)
		}
	}
	return nil
}

func declaredFacts(declared []FactField, facts map[string]FactValue) error {
	for name, value := range facts {
		found := false
		for i := range declared {
			if declared[i].Name == name {
				if declared[i].Kind != value.Kind() {
					return invalid("derived fact kind differs from its declaration: " + name)
				}
				found = true
				break
			}
		}
		if !found {
			return invalid("derived fact is not declared: " + name)
		}
	}
	return nil
}

// validFactName reports whether s matches [a-z][a-zA-Z0-9.]{0,63}.
func validFactName(s string) bool { return validName(s, MaxFactNameBytes) }

func validName(s string, limit int) bool {
	if len(s) == 0 || len(s) > limit || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.') {
			return false
		}
	}
	return true
}

func validFactKind(kind FactKind) bool {
	switch kind {
	case FactKindString, FactKindStrings, FactKindStringMap, FactKindBool, FactKindNumber:
		return true
	}
	return false
}

// hostFactName reports names the host derives for every observation of t.
func hostFactName(t *ResourceType, name string) bool {
	switch name {
	case "name", "type", "labels":
		return true
	}
	for _, d := range t.IdentityDimensions {
		if d.Name == name {
			return true
		}
	}
	for _, d := range t.QueryDimensions {
		if d.Name == name {
			return true
		}
	}
	return false
}

// validateDerivedSchema checks a type's declared facts and link relations.
func validateDerivedSchema(t *ResourceType) error {
	if len(t.Facts) > MaxFactFields {
		return limited("declared fact limit")
	}
	for i, f := range t.Facts {
		if !validFactName(f.Name) {
			return invalid("invalid fact name")
		}
		if !validFactKind(f.Kind) {
			return invalid("invalid fact kind")
		}
		if !validFactTrack(f.Track) {
			return invalid("invalid fact tracking")
		}
		if len(f.Description) > maxFactDescription {
			return limited("fact description limit")
		}
		if err := text(f.Description, false); err != nil {
			return err
		}
		if hostFactName(t, f.Name) {
			return invalid("fact name is derived by the host: " + f.Name)
		}
		for _, previous := range t.Facts[:i] {
			if previous.Name == f.Name {
				return invalid("duplicate fact declaration")
			}
		}
	}
	if len(t.Links) > MaxLinkRelations {
		return limited("declared link relation limit")
	}
	for i, relation := range t.Links {
		if !RelationshipType(relation).Valid() {
			return invalid("invalid link relation")
		}
		for _, previous := range t.Links[:i] {
			if previous == relation {
				return invalid("duplicate link relation declaration")
			}
		}
	}
	return nil
}

func factText(s string, required bool) error {
	if len(s) > MaxFactTextBytes {
		return limited("fact text limit")
	}
	return text(s, required)
}

func validateFactValue(v FactValue) error {
	switch v.Kind() {
	case FactKindString:
		return factText(*v.String, false)
	case FactKindStrings:
		if len(v.Strings) > MaxFactListItems {
			return limited("fact list limit")
		}
		for _, s := range v.Strings {
			if err := factText(s, false); err != nil {
				return err
			}
		}
	case FactKindStringMap:
		if len(v.StringMap) > MaxFactMapEntries {
			return limited("fact map limit")
		}
		for key, value := range v.StringMap {
			if err := factText(key, true); err != nil {
				return err
			}
			if err := factText(value, false); err != nil {
				return err
			}
		}
	case FactKindBool:
	case FactKindNumber:
		if math.IsNaN(*v.Number) || math.IsInf(*v.Number, 0) {
			return invalid("fact number must be finite")
		}
	default:
		return invalid("fact value requires exactly one kind")
	}
	return nil
}

func validateFactMap(facts map[string]FactValue) error {
	if len(facts) > MaxDerivedFacts {
		return limited("derived fact limit")
	}
	for name, value := range facts {
		if !validFactName(name) {
			return invalid("invalid fact name")
		}
		if err := validateFactValue(value); err != nil {
			return err
		}
	}
	return nil
}

func validateDerivedFacts(d DerivedFacts) error {
	if err := validateFactMap(d.Facts); err != nil {
		return err
	}
	if len(d.Parts) > MaxDerivedParts {
		return limited("derived part limit")
	}
	for i, part := range d.Parts {
		if !validFactName(part.Category) {
			return invalid("invalid part category")
		}
		if err := factText(part.Name, true); err != nil {
			return err
		}
		for _, previous := range d.Parts[:i] {
			if previous.Category == part.Category && previous.Name == part.Name {
				return invalid("duplicate derived part")
			}
		}
		if err := validateFactMap(part.Facts); err != nil {
			return err
		}
	}
	if len(d.Links) > MaxDerivedLinks {
		return limited("derived link limit")
	}
	for i := range d.Links {
		if err := validateDerivedLink(&d.Links[i]); err != nil {
			return err
		}
	}
	// The per-field bounds alone allow far more than any frame holds.
	if DerivedWireSize(d) > MaxDerivedBytes || derivedWireNodes(d) > MaxDerivedNodes {
		return limited("derived facts aggregate limit")
	}
	return nil
}

func validateDerivedLink(link *DerivedLink) error {
	relation := RelationshipType(link.Relation)
	if !relation.Valid() {
		return invalid("invalid link relation")
	}
	if err := validateRelationshipDirection(relation, link.Direction); err != nil {
		return err
	}
	if err := validateReference(link.Target); err != nil {
		return err
	}
	if err := factText(link.UID, false); err != nil {
		return err
	}
	if link.UID != "" && link.Target.Incarnation != nil && *link.Target.Incarnation != link.UID {
		return invalid("link uid differs from target incarnation")
	}
	return validateFactMap(link.Facts)
}
