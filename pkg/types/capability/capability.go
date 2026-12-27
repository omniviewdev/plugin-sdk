// Package capability is the one list of plugin capabilities.
//
// A capability is a name in a plugin's plugin.yaml `capabilities` list. The list
// is a table: a later plan adds or removes one row, and nothing else in the SDK
// or the host keeps its own copy of the names. The package imports nothing from
// the SDK, so config, theme, types and ident can all import it.
package capability

import (
	"fmt"
	"slices"
)

// Capability is a plugin capability name. A string type matches the YAML and
// JSON values directly.
type Capability string

const (
	// Resource enables resource discovery and operations.
	Resource Capability = "resource"
	// Exec enables remote command execution.
	Exec Capability = "exec"
	// Networker enables network forwarding.
	Networker Capability = "networker"
	// Log enables log streaming.
	Log Capability = "log"
	// LogV2 enables log streaming for a set of sources, contract v2 (package
	// pkg/v2/logs). A plugin registers it beside "log", or instead of it.
	LogV2 Capability = "log.v2"
	// Metric enables metric queries.
	Metric Capability = "metric"
	// Settings enables plugin settings.
	Settings Capability = "settings"
	// Credential enables credential type, issuer, or consumer slot declarations.
	Credential Capability = "credential"
	// UI enables frontend components without requiring a backend process.
	UI Capability = "ui"
	// Visuals ships declarative visual packs (plugin.yaml visuals.packs).
	// It requires neither a backend process nor frontend components.
	Visuals Capability = "visuals"
	// Themes ships declarative theme families (plugin.yaml themes.families).
	// It requires neither a backend process nor frontend components.
	Themes Capability = "themes"
	// Checks ships declarative check packs (plugin.yaml checks.packs).
	// It requires neither a backend process nor frontend components.
	Checks Capability = "checks"
	// Agent ships guidance for agents (plugin.yaml agent): instructions, prompts
	// and skills as files in the bundle. It requires neither a backend process
	// nor frontend components.
	Agent Capability = "agent"
	// Signals serves metrics, logs and events as signal frames (package
	// pkg/signals/plugin). A plugin registers it beside "metric", "log" and
	// "log.v2", or instead of them. A host released before this name existed
	// refuses a plugin that declares it: v0.58.0 and earlier refuse the manifest
	// value, and a host refuses a reported capability that it does not know. The
	// host is upgraded first.
	Signals Capability = "signals"
	// Views ships view files (plugin.yaml views.files): the Overview of a type, written as data. It requires neither a
	// backend process nor frontend components. Omniview 0.36 installs a plugin that declares it and shows nothing of
	// it; a later app without this name refuses the plugin's manifest. A plugin states min_ide_version all the same,
	// which a marketplace listing goes by.
	Views Capability = "views"
)

// row is one capability: its name and the one kind it belongs to. A capability
// is backend (needs a plugin process), data (needs neither process nor UI), or
// neither (ui).
type row struct {
	name    Capability
	backend bool
	data    bool
}

// table is the list. Its order is the order of Names. A function returns the
// array by value, so no package variable holds it.
func table() [15]row {
	return [...]row{
		{name: Resource, backend: true},
		{name: Exec, backend: true},
		{name: Networker, backend: true},
		{name: Log, backend: true},
		{name: LogV2, backend: true},
		{name: Metric, backend: true},
		{name: Settings, backend: true},
		{name: Credential, backend: true},
		{name: UI},
		{name: Visuals, data: true},
		{name: Themes, data: true},
		{name: Checks, data: true},
		{name: Agent, data: true},
		{name: Views, data: true},
		{name: Signals, backend: true},
	}
}

func find(name string) (row, bool) {
	for _, r := range table() {
		if string(r.name) == name {
			return r, true
		}
	}
	return row{}, false
}

// Parse returns the capability of a name. It is the one way to ask whether a
// name is a capability: an unknown, empty or differently cased name is not.
func Parse(name string) (Capability, bool) {
	r, ok := find(name)
	return r.name, ok
}

// Names returns every capability name, in table order. The caller owns the slice.
func Names() []string {
	rows := table()
	names := make([]string, len(rows))
	for i, r := range rows {
		names[i] = string(r.name)
	}
	return names
}

// IsBackend reports whether the capability needs a backend plugin process.
func (c Capability) IsBackend() bool {
	r, _ := find(string(c))
	return r.backend
}

// IsData reports whether the capability needs neither a backend nor a UI.
func (c Capability) IsData() bool {
	r, _ := find(string(c))
	return r.data
}

// String implements fmt.Stringer.
func (c Capability) String() string {
	return string(c)
}

// Validate refuses a name that is not a capability and a name listed twice. The
// error names the first offender and nothing more.
func Validate(names []string) error {
	for i, name := range names {
		if _, ok := find(name); !ok {
			return fmt.Errorf("unknown capability %q", name)
		}
		if slices.Contains(names[:i], name) {
			return fmt.Errorf("duplicate capability %q", name)
		}
	}
	return nil
}

// HasBackend reports whether any name is a backend capability.
func HasBackend(names []string) bool {
	return slices.ContainsFunc(names, func(name string) bool { return Capability(name).IsBackend() })
}
