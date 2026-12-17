// Package types defines shared plugin metadata, connection state, and request context values.
package types

import (
	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/theme"
)

// Capability represents a plugin capability as a string type.
// Using strings allows direct matching with YAML/JSON config values
// and makes adding new capabilities non-breaking.
type Capability string

const (
	// CapabilityResource enables resource discovery and operations.
	CapabilityResource Capability = "resource"
	// CapabilityExec enables remote command execution.
	CapabilityExec Capability = "exec"
	// CapabilityNetworker enables network forwarding.
	CapabilityNetworker Capability = "networker"
	// CapabilityLog enables log streaming.
	CapabilityLog Capability = "log"
	// CapabilityLogV2 enables log streaming for a set of sources, contract v2 (package
	// pkg/v2/logs). A plugin registers it beside "log", or instead of it.
	CapabilityLogV2 Capability = "log.v2"
	// CapabilityMetric enables metric queries.
	CapabilityMetric Capability = "metric"
	// CapabilitySettings enables plugin settings.
	CapabilitySettings Capability = "settings"
	// CapabilityTools enables tool execution.
	CapabilityTools Capability = "tools"
	// CapabilityCredential enables credential type, issuer, or consumer slot declarations.
	CapabilityCredential Capability = "credential"
	// CapabilityUI enables frontend components without requiring a backend process.
	CapabilityUI Capability = "ui"
	// CapabilityVisuals ships declarative visual packs (plugin.yaml visuals.packs).
	// It requires neither a backend process nor frontend components.
	CapabilityVisuals Capability = "visuals"
	// CapabilityThemes ships declarative theme families (plugin.yaml themes.families).
	// It requires neither a backend process nor frontend components.
	CapabilityThemes Capability = theme.Capability
	// CapabilityChecks ships declarative check packs (plugin.yaml checks.packs).
	// It requires neither a backend process nor frontend components.
	CapabilityChecks Capability = config.ChecksCapability
)

// IsBackend returns true if this capability requires a backend plugin process.
func (c Capability) IsBackend() bool {
	switch c {
	case CapabilityResource, CapabilityExec, CapabilityNetworker,
		CapabilityLog, CapabilityLogV2, CapabilityMetric, CapabilitySettings, CapabilityTools, CapabilityCredential:
		return true
	default:
		return false
	}
}

// IsData reports whether this capability needs neither a backend nor a UI.
func (c Capability) IsData() bool {
	return c == CapabilityVisuals || c == CapabilityThemes || c == CapabilityChecks
}

// HasOnlyDataCapabilities reports whether every declared capability is data-only.
// An empty or unknown capability list does not classify a plugin as data-only.
func HasOnlyDataCapabilities(capabilities []string) bool {
	if len(capabilities) == 0 {
		return false
	}
	for _, name := range capabilities {
		if !Capability(name).IsData() {
			return false
		}
	}
	return true
}

// String implements the Stringer interface.
func (c Capability) String() string {
	return string(c)
}

// AllCapabilities returns all known capabilities.
func AllCapabilities() []Capability {
	return []Capability{
		CapabilityResource,
		CapabilityExec,
		CapabilityNetworker,
		CapabilityLog,
		CapabilityLogV2,
		CapabilityMetric,
		CapabilitySettings,
		CapabilityTools,
		CapabilityCredential,
		CapabilityUI,
		CapabilityVisuals,
		CapabilityThemes,
		CapabilityChecks,
	}
}

// ParseCapability converts a string to a Capability.
// Returns the Capability and true if valid, or empty and false if unknown.
func ParseCapability(s string) (Capability, bool) {
	c := Capability(s)
	if c.IsBackend() || c == CapabilityUI || c.IsData() {
		return c, true
	}
	return "", false
}
