// Package types defines shared plugin metadata, connection state, and request context values.
package types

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
	// CapabilityAuditEvidence enables finite, typed audit evidence reads.
	CapabilityAuditEvidence Capability = "audit.evidence"
	// CapabilityUI enables frontend components without requiring a backend process.
	CapabilityUI Capability = "ui"
	// CapabilityVisuals ships declarative visual packs (plugin.yaml visuals.packs).
	// It requires neither a backend process nor frontend components.
	CapabilityVisuals Capability = "visuals"
)

// IsBackend returns true if this capability requires a backend plugin process.
func (c Capability) IsBackend() bool {
	switch c {
	case CapabilityResource, CapabilityExec, CapabilityNetworker,
		CapabilityLog, CapabilityLogV2, CapabilityMetric, CapabilitySettings, CapabilityTools, CapabilityCredential, CapabilityAuditEvidence:
		return true
	case CapabilityUI, CapabilityVisuals:
		return false
	default:
		return false
	}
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
		CapabilityAuditEvidence,
		CapabilityUI,
		CapabilityVisuals,
	}
}

// ParseCapability converts a string to a Capability.
// Returns the Capability and true if valid, or empty and false if unknown.
func ParseCapability(s string) (Capability, bool) {
	c := Capability(s)
	if c.IsBackend() || c == CapabilityUI || c == CapabilityVisuals {
		return c, true
	}
	return "", false
}
