package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/omniviewdev/plugin-sdk/pkg/typeselect"
)

// ExportsSpec declares services this plugin offers to installed consumers.
type ExportsSpec struct {
	Connections *ConnectionExport `json:"connections,omitempty" yaml:"connections,omitempty"`
}

// RequiresSpec declares services this plugin needs from installed owners.
type RequiresSpec struct {
	Connections []ConnectionRequirement `json:"connections" yaml:"connections"`
}

// ConnectionExport limits exported operations to resource patterns. A pattern is a selector of package typeselect.
// "*" lends every type for catalog, get and enumerate, and never for update: an update needs a named type or group
// beside it in the same grant.
//
// Operations and ResourceTypes are the first grant: each of its operations on each of its types. Grants adds further
// ones, and an operation of one grant never reaches a type of another. What grants hold of one type adds up.
// [ConnectionExport.AsGrants] and [ConnectionExport.Pairs] read both: a reader of what is lent uses them and not the
// fields. A host that does not know grants either refuses the manifest or reads the first grant alone, so it never
// lends more than the newer one means: keep in the first what an older host is to lend.
type ConnectionExport struct {
	Operations    []string           `json:"operations,omitempty"     yaml:"operations,omitempty"`
	ResourceTypes []string           `json:"resource_types,omitempty" yaml:"resource_types,omitempty"`
	Grants        []RequirementGrant `json:"grants,omitempty"         yaml:"grants,omitempty"`
	// Actions are the ids of this plugin's actions that a fix of a borrower's check may suggest, on an object of a
	// type that is lent to it for update. The host runs one as this plugin's own action, on the person's yes. An
	// export that names none opens none. Omniview 0.36.0 ignores the key.
	Actions []string `json:"actions,omitempty" yaml:"actions,omitempty"`
}

// AsGrants is what the export lends as grants: the first block, where it is written, and then Grants. The caller does
// not write into it.
func (e ConnectionExport) AsGrants() []RequirementGrant {
	if e.Grants != nil && e.Operations == nil && e.ResourceTypes == nil {
		return e.Grants
	}
	return append([]RequirementGrant{{Operations: e.Operations, ResourceTypes: e.ResourceTypes}}, e.Grants...)
}

// Pairs is what the export lends, each pair of an operation and a pattern once, in the order written. An update of
// every type is written by no grant's meaning and is left out.
func (e ConnectionExport) Pairs() []ConnectionPair {
	return slices.DeleteFunc(pairsOf(e.AsGrants()), func(pair ConnectionPair) bool {
		return pair.Operation == operationUpdate && pair.ResourceType == everyType
	})
}

// ConnectionRequirement names one owner and what a consumer needs of it: pairs of an operation and a resource type.
// It is written in one of two forms and never both. Operations and ResourceTypes are one grant: each of its
// operations on each of its types. Grants holds several, and an operation of one grant never reaches a type of
// another. [ConnectionRequirement.Pairs] and [ConnectionRequirement.Asks] read both forms: a reader of what is asked
// uses them and not the fields.
type ConnectionRequirement struct {
	Plugin        string             `json:"plugin"                   yaml:"plugin"`
	Operations    []string           `json:"operations,omitempty"     yaml:"operations,omitempty"`
	ResourceTypes []string           `json:"resource_types,omitempty" yaml:"resource_types,omitempty"`
	Grants        []RequirementGrant `json:"grants,omitempty"         yaml:"grants,omitempty"`
	// Optional says the plugin runs without this access: a refusal stops the offers that need it, not the plugin.
	Optional bool `json:"optional,omitempty" yaml:"optional,omitempty"`
}

// RequirementGrant asks each of its operations on each of its resource types.
type RequirementGrant struct {
	Operations    []string `json:"operations"     yaml:"operations"`
	ResourceTypes []string `json:"resource_types" yaml:"resource_types"`
}

// ConnectionPair is one operation on one resource type pattern.
type ConnectionPair struct {
	Operation    string
	ResourceType string
}

// AsGrants is what the requirement asks as grants, in whichever form it is written: the short form is one grant. A
// reader that shows the grants apart uses it. The caller does not write into it.
func (r ConnectionRequirement) AsGrants() []RequirementGrant {
	if r.Grants != nil {
		return r.Grants
	}
	return []RequirementGrant{{Operations: r.Operations, ResourceTypes: r.ResourceTypes}}
}

// Pairs is what the requirement asks for, each pair once, in the order written.
func (r ConnectionRequirement) Pairs() []ConnectionPair { return pairsOf(r.AsGrants()) }

func pairsOf(grants []RequirementGrant) []ConnectionPair {
	var pairs []ConnectionPair
	seen := map[ConnectionPair]bool{}
	for _, grant := range grants {
		for _, operation := range grant.Operations {
			for _, pattern := range grant.ResourceTypes {
				if pair := (ConnectionPair{Operation: operation, ResourceType: pattern}); !seen[pair] {
					seen[pair] = true
					pairs = append(pairs, pair)
				}
			}
		}
	}
	return pairs
}

// Asks reports whether the requirement asks for the operation on a literal resource type. It says nothing of what
// the owner gives: [ConnectionGrant.Allows] does.
func (r ConnectionRequirement) Asks(operation, resourceType string) bool {
	return literalType(resourceType) && slices.ContainsFunc(r.AsGrants(), func(grant RequirementGrant) bool {
		return slices.Contains(grant.Operations, operation) && coveredBy(grant.ResourceTypes, resourceType)
	})
}

func literalType(resourceType string) bool {
	return resourceType != "" && !strings.Contains(resourceType, everyType)
}

func coveredBy(patterns []string, resourceType string) bool {
	return slices.ContainsFunc(patterns, func(pattern string) bool { return patternCovers(pattern, resourceType) })
}

const (
	// everyType is the pattern of an export of all types. A requirement names what it reads and may not hold it.
	everyType = "*"

	operationCatalog   = "catalog"
	operationGet       = "get"
	operationEnumerate = "enumerate"
	operationUpdate    = "update"

	// maxRequirementPairs bounds what one requirement asks, over all its grants.
	maxRequirementPairs = 1000
	// maxExportTypes bounds the types of an export: a grant compares each asked pair with each of them.
	maxExportTypes = 1000
	// maxExportActions and maxActionNameBytes bound the actions that an export names.
	maxExportActions   = 100
	maxActionNameBytes = 128
)

// validateConnectionLists rejects empty, duplicate, or unsupported declarations. Only an export may hold "*".
func validateConnectionLists(operations, patterns []string, export bool) error {
	if len(operations) == 0 || len(patterns) == 0 {
		return fmt.Errorf("connection operations and resource types must not be empty")
	}
	seen := map[string]bool{}
	for _, op := range operations {
		if op != operationCatalog && op != operationGet && op != operationEnumerate && op != operationUpdate {
			return fmt.Errorf("unknown connection operation %q", op)
		}
		if seen[op] {
			return fmt.Errorf("duplicate connection operation %q", op)
		}
		seen[op] = true
	}
	seen = map[string]bool{}
	for _, p := range patterns {
		if !typeselect.Valid(p) || p == everyType && !export {
			return fmt.Errorf("invalid resource pattern %q", p)
		}
		if seen[p] {
			return fmt.Errorf("duplicate resource pattern %q", p)
		}
		seen[p] = true
	}
	onlyEvery := len(patterns) == 1 && patterns[0] == everyType
	if export && onlyEvery && len(operations) == 1 && operations[0] == operationUpdate {
		return errors.New("an export of every type for update alone lends nothing")
	}
	return nil
}

// Validate checks data packs, themes, plugin roles, telemetry, and connection declarations.
func (m PluginMeta) Validate() error {
	_, err := m.validateAt()
	return err
}

// validateAt is Validate with the key path of the declaration that it refuses.
// ValidatePublish reports the path and not the error text, which can quote a
// manifest value.
func (m PluginMeta) validateAt() (string, error) {
	if path, err := m.validateDataDeclarationsAt(); err != nil {
		return path, err
	}
	if m.Exports != nil && m.Exports.Connections != nil {
		if err := m.Exports.Connections.validate(); err != nil {
			return pathExportsConnections, err
		}
	}
	if err := m.validateRequires(); err != nil {
		return pathRequiresConnections, err
	}
	return "", nil
}

// validate checks every grant of the export.
func (e ConnectionExport) validate() error {
	if e.Grants != nil && len(e.Grants) == 0 {
		return errors.New("connection grants must not be empty")
	}
	// Counted before the lists are read: a host compares each asked pair with each type of each grant.
	types := 0
	for _, grant := range e.AsGrants() {
		if types += len(grant.ResourceTypes); types > maxExportTypes {
			return fmt.Errorf("an export holds at most %d resource types", maxExportTypes)
		}
	}
	for _, grant := range e.AsGrants() {
		if err := validateConnectionLists(grant.Operations, grant.ResourceTypes, true); err != nil {
			return err
		}
		// A type that is changed is read first. An export of one block keeps what it could always say.
		if e.Grants != nil && !slices.ContainsFunc(grant.Operations, func(op string) bool { return op != operationUpdate }) {
			return errors.New("an export with grants lends a read (catalog, get or enumerate) in every grant that lends update")
		}
	}
	return e.validateActions()
}

// validateActions checks the actions that the export names. A person is shown the names, so one holds nothing that
// is not printed.
func (e ConnectionExport) validateActions() error {
	if e.Actions == nil {
		return nil
	}
	if len(e.Actions) == 0 || len(e.Actions) > maxExportActions {
		return fmt.Errorf("an export that names actions names 1 to %d", maxExportActions)
	}
	if !slices.ContainsFunc(e.Pairs(), func(pair ConnectionPair) bool { return pair.Operation == operationUpdate }) {
		return errors.New("an export that names actions lends update of a type")
	}
	seen := map[string]bool{}
	for _, name := range e.Actions {
		if name == "" || len(name) > maxActionNameBytes || !utf8.ValidString(name) ||
			strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) {
			return fmt.Errorf("an exported action name is 1 to %d printed bytes", maxActionNameBytes)
		}
		if seen[name] {
			return fmt.Errorf("duplicate exported action %q", name)
		}
		seen[name] = true
	}
	return nil
}

// validateRequires checks the connection requirements of the manifest.
func (m PluginMeta) validateRequires() error {
	if m.Requires == nil {
		return nil
	}
	if m.Requires.Connections != nil && len(m.Requires.Connections) == 0 {
		return errors.New("connection requirements must not be empty")
	}
	seen := map[string]bool{}
	for _, r := range m.Requires.Connections {
		if strings.TrimSpace(r.Plugin) == "" || r.Plugin == m.ID {
			return fmt.Errorf("invalid connection owner %q", r.Plugin)
		}
		if seen[r.Plugin] {
			return fmt.Errorf("duplicate connection owner %q", r.Plugin)
		}
		seen[r.Plugin] = true
		if err := r.validateGrants(); err != nil {
			return err
		}
	}
	return nil
}

// validateGrants checks the one form that the requirement is written in.
func (r ConnectionRequirement) validateGrants() error {
	if r.Grants != nil {
		if r.Operations != nil || r.ResourceTypes != nil {
			return errors.New("a connection requirement holds grants, or operations and resource_types, never both")
		}
		if len(r.Grants) == 0 {
			return errors.New("connection grants must not be empty")
		}
	}
	// Counted before the lists are read: a reader of pairs pays for each, and twice where it searches them.
	pairs := 0
	for _, grant := range r.AsGrants() {
		if pairs += len(grant.Operations) * len(grant.ResourceTypes); pairs > maxRequirementPairs {
			return fmt.Errorf("a connection requirement asks at most %d pairs of an operation and a resource type",
				maxRequirementPairs)
		}
		if err := validateConnectionLists(grant.Operations, grant.ResourceTypes, false); err != nil {
			return err
		}
	}
	return nil
}

// patternCovers checks complete containment without normalizing either pattern. A wildcard matches a nonempty suffix:
// "a/*" does not cover the type "a/".
func patternCovers(pattern, required string) bool {
	return typeselect.Covers(pattern, required) && pattern != required+everyType
}

// offered is what an export gives of one asked pair: the asked pattern where a pattern of the export covers it, and
// otherwise the patterns of the export that it covers, which are narrower. It is never more than was asked and never
// more than is exported. The second answer is true where all of what was asked is given.
func offered(lent []RequirementGrant, asked ConnectionPair, rules grantRules) ([]string, bool) {
	var narrower []string
	for _, grant := range lent {
		if !slices.Contains(grant.Operations, asked.Operation) {
			continue
		}
		for _, pattern := range grant.ResourceTypes {
			if pattern == everyType && (!rules.everyType || asked.Operation == operationUpdate) {
				continue
			}
			if patternCovers(pattern, asked.ResourceType) {
				return []string{asked.ResourceType}, true
			}
			if patternCovers(asked.ResourceType, pattern) {
				narrower = append(narrower, pattern)
			}
		}
	}
	return narrower, false
}

// GrantOption is what a host says of itself when it grants.
type GrantOption func(*grantRules)

type grantRules struct{ everyType bool }

// LendEveryType makes an export of "*" count; without it "*" lends nothing, and a requirement that needs it is refused.
//
// "*" covers every type of the owner, sensitive ones with it, and an owner cannot exclude one. A host passes this only
// if it holds back from every borrower, on each call: a type whose history is sensitive, a type hidden from agents
// (AgentValuesHidden), and the write-only values of what it lends.
func LendEveryType() GrantOption { return func(rules *grantRules) { rules.everyType = true } }

// ConnectionGrant is an immutable snapshot of what an owner gives of a consumer's requirement: the patterns granted
// for each operation.
type ConnectionGrant struct {
	types   map[string][]string
	missing []ConnectionPair
}

// NotExportedError refuses a requirement that the owner does not export: one that is not optional and is not
// exported in full, or one of which nothing is exported. Its text holds no value of a manifest; Missing does, for a
// caller that tells a person what is not offered.
type NotExportedError struct {
	// Missing are the asked pairs that the owner does not export, wholly or in part, in the order written.
	Missing []ConnectionPair
}

func (e *NotExportedError) Error() string {
	return "connection grant: the owner does not export what is required"
}

// GrantConnections gives what the owner exports of the requirement. A requirement that is not optional is given
// whole or refused. Of an optional one, a pair that the owner does not export, wholly or in part, is left out and
// answered by [ConnectionGrant.Missing], and the others are given; it is refused where nothing is left. A refusal for
// what is not exported is a [*NotExportedError]. Its errors hold no value of a manifest.
func GrantConnections(consumer, owner PluginMeta, options ...GrantOption) (ConnectionGrant, error) {
	// Validate's errors quote what a manifest holds; a grant's error does not.
	if consumer.Validate() != nil {
		return ConnectionGrant{}, errors.New("connection grant: the manifest of the consumer is invalid")
	}
	if owner.Validate() != nil {
		return ConnectionGrant{}, errors.New("connection grant: the manifest of the owner is invalid")
	}
	var rules grantRules
	for _, option := range options {
		option(&rules)
	}
	ofOwner := func(r ConnectionRequirement) bool { return r.Plugin == owner.ID }
	at := -1
	if consumer.Requires != nil {
		at = slices.IndexFunc(consumer.Requires.Connections, ofOwner)
	}
	if at < 0 {
		return ConnectionGrant{}, errors.New("connection requirement missing")
	}
	requirement := consumer.Requires.Connections[at]
	if owner.Exports == nil || owner.Exports.Connections == nil {
		return ConnectionGrant{}, &NotExportedError{Missing: requirement.Pairs()}
	}
	grant := ConnectionGrant{types: map[string][]string{}, missing: nil}
	lent := owner.Exports.Connections.AsGrants()
	for _, asked := range requirement.Pairs() {
		patterns, whole := offered(lent, asked, rules)
		if !whole {
			grant.missing = append(grant.missing, asked)
		}
		for _, pattern := range patterns {
			if !slices.Contains(grant.types[asked.Operation], pattern) {
				grant.types[asked.Operation] = append(grant.types[asked.Operation], pattern)
			}
		}
	}
	if len(grant.types) == 0 || !requirement.Optional && len(grant.missing) != 0 {
		return ConnectionGrant{}, &NotExportedError{Missing: grant.missing}
	}
	return grant, nil
}

// Allows checks an operation and literal resource type against what is granted.
func (g ConnectionGrant) Allows(operation, resourceType string) bool {
	return literalType(resourceType) && coveredBy(g.types[operation], resourceType)
}

// Missing are the asked pairs of an optional requirement that the owner does not export, wholly or in part, in the
// order written. Of a group that is exported only in part, [ConnectionGrant.Allows] says which types are given.
func (g ConnectionGrant) Missing() []ConnectionPair { return slices.Clone(g.missing) }
