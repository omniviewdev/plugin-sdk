package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"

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
// beside it.
type ConnectionExport struct {
	Operations    []string `json:"operations" yaml:"operations"`
	ResourceTypes []string `json:"resource_types" yaml:"resource_types"`
}

// ConnectionRequirement names one owner and the complete access a consumer needs.
type ConnectionRequirement struct {
	Plugin        string   `json:"plugin" yaml:"plugin"`
	Operations    []string `json:"operations" yaml:"operations"`
	ResourceTypes []string `json:"resource_types" yaml:"resource_types"`
	// Optional says the plugin runs without this access: a refusal stops the offers that need it, not the plugin.
	Optional bool `json:"optional,omitempty" yaml:"optional,omitempty"`
}

const (
	// everyType is the pattern of an export of all types. A requirement names what it reads and may not hold it.
	everyType = "*"

	operationUpdate = "update"
)

// validateConnectionLists rejects empty, duplicate, or unsupported declarations. Only an export may hold "*".
func validateConnectionLists(operations, patterns []string, export bool) error {
	if len(operations) == 0 || len(patterns) == 0 {
		return fmt.Errorf("connection operations and resource types must not be empty")
	}
	seen := map[string]bool{}
	for _, op := range operations {
		if op != "catalog" && op != "get" && op != "enumerate" && op != operationUpdate {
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
		export := m.Exports.Connections
		if err := validateConnectionLists(export.Operations, export.ResourceTypes, true); err != nil {
			return pathExportsConnections, err
		}
	}
	if err := m.validateRequires(); err != nil {
		return pathRequiresConnections, err
	}
	return "", nil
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
		if err := validateConnectionLists(r.Operations, r.ResourceTypes, false); err != nil {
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

// exportedFor reports whether a pattern of an export lends what is required for the operation.
func exportedFor(export []string, operation, required string, rules grantRules) bool {
	return slices.ContainsFunc(export, func(pattern string) bool {
		if pattern == everyType && (!rules.everyType || operation == operationUpdate) {
			return false
		}
		return patternCovers(pattern, required)
	})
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

// ConnectionGrant is an immutable snapshot of an admitted consumer requirement: the patterns granted for each
// operation.
type ConnectionGrant struct {
	types map[string][]string
}

// GrantConnections requires full owner coverage and never returns a partial grant, also of an optional requirement.
// Its error names an operation and a resource type by their positions in the requirement, never by their values.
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
	if consumer.Requires == nil || owner.Exports == nil || owner.Exports.Connections == nil {
		return ConnectionGrant{}, fmt.Errorf("connection grant missing")
	}
	var requirement *ConnectionRequirement
	for i := range consumer.Requires.Connections {
		if consumer.Requires.Connections[i].Plugin == owner.ID {
			requirement = &consumer.Requires.Connections[i]
			break
		}
	}
	if requirement == nil {
		return ConnectionGrant{}, fmt.Errorf("connection requirement missing")
	}
	export := owner.Exports.Connections
	patterns := slices.Clone(requirement.ResourceTypes)
	grant := ConnectionGrant{types: make(map[string][]string, len(requirement.Operations))}
	for i, op := range requirement.Operations {
		if !slices.Contains(export.Operations, op) {
			return ConnectionGrant{}, fmt.Errorf("connection operation %d of the requirement is not exported", i)
		}
		for j, p := range patterns {
			if !exportedFor(export.ResourceTypes, op, p, rules) {
				// op is one of the four words that Validate admits, so naming it repeats nothing of the manifest.
				return ConnectionGrant{}, fmt.Errorf(
					"resource type %d of the requirement is not exported for %s (operation %d)", j, op, i)
			}
		}
		grant.types[op] = patterns
	}
	return grant, nil
}

// Allows checks an operation and literal resource type against the admitted requirement.
func (g ConnectionGrant) Allows(operation, resourceType string) bool {
	if resourceType == "" || strings.Contains(resourceType, everyType) {
		return false
	}
	return slices.ContainsFunc(g.types[operation], func(p string) bool { return patternCovers(p, resourceType) })
}
