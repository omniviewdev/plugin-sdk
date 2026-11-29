package types

import (
	"fmt"
	"io"
	"os"
	"slices"

	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
)

// PluginType is the legacy integer enum for plugin capabilities.
//
// Deprecated: Use Capability instead.
type PluginType int

const (
	// ExecutorPlugin identifies the legacy remote-execution capability.
	ExecutorPlugin PluginType = iota
	// FilesystemPlugin identifies the legacy filesystem capability.
	FilesystemPlugin
	// LogPlugin identifies the legacy log-streaming capability.
	LogPlugin
	// MetricPlugin identifies the legacy metric-query capability.
	MetricPlugin
	// ReporterPlugin identifies the legacy reporting capability.
	ReporterPlugin
	// ResourcePlugin identifies the legacy resource capability.
	ResourcePlugin
	// SettingsPlugin identifies the legacy settings capability.
	SettingsPlugin
	// NetworkerPlugin identifies the legacy network-forwarding capability.
	NetworkerPlugin
	// UIPlugin identifies the legacy frontend capability.
	UIPlugin
	// CredentialPlugin identifies the credential capability in legacy plugin metadata.
	CredentialPlugin
)

// String returns the manifest capability name, or "unknown" for an unrecognized value.
func (pt PluginType) String() string {
	switch pt {
	case ExecutorPlugin:
		return "exec"
	case FilesystemPlugin:
		return "filesystem"
	case LogPlugin:
		return "log"
	case MetricPlugin:
		return "metric"
	case ReporterPlugin:
		return "reporter"
	case ResourcePlugin:
		return "resource"
	case SettingsPlugin:
		return "settings"
	case NetworkerPlugin:
		return "networker"
	case UIPlugin:
		return "ui"
	case CredentialPlugin:
		return CapabilityCredential.String()
	default:
		return "unknown"
	}
}

// MarshalText encodes the legacy capability using its manifest name.
func (pt PluginType) MarshalText() ([]byte, error) {
	return []byte(pt.String()), nil
}

// ToCapability converts a legacy PluginType to the new Capability type.
func (pt PluginType) ToCapability() Capability {
	return Capability(pt.String())
}

// PluginInfo represents the display/API-facing view of a plugin.
// This type is safe to serialize to JSON for the frontend.
// Runtime fields (RPCClient, PluginClient) live in the host-only PluginRecord.
type PluginInfo struct {
	ID           string            `json:"id"`
	Metadata     config.PluginMeta `json:"metadata"`
	Phase        string            `json:"phase"`
	Enabled      bool              `json:"enabled"`
	DevMode      bool              `json:"devMode"`
	DevPath      string            `json:"devPath,omitempty"`
	Capabilities []Capability      `json:"capabilities"`
	LastError    string            `json:"lastError,omitempty"`
}

// Plugin is the legacy type that combines display + runtime state.
//
// Deprecated: New code should use PluginInfo for display and
// host-side PluginRecord for runtime state.
type Plugin struct {
	ID           string              `json:"id"`
	Metadata     config.PluginMeta   `json:"metadata"`
	Config       config.PluginConfig `json:"-"`
	Enabled      bool                `json:"enabled"`
	Running      bool                `json:"running"`
	DevMode      bool                `json:"devMode"`
	DevPath      string              `json:"devPath"`
	Loading      bool                `json:"loading"`
	LoadError    string              `json:"loadError"`
	Phase        string              `json:"phase,omitempty"`
	Capabilities []PluginType        `json:"capabilities"`
	LastError    string              `json:"lastError,omitempty"`

	// Runtime fields — not serialized.
	RPCClient    any `json:"-"`
	PluginClient any `json:"-"`
}

// HasCapability reports whether the legacy capability list contains capability.
func (p *Plugin) HasCapability(capability PluginType) bool {
	return slices.Contains(p.Capabilities, capability)
}

// SetEnabled marks the plugin enabled without starting its process.
func (p *Plugin) SetEnabled() {
	p.Enabled = true
}

// GetRPCClient returns the host-owned RPC client without transferring ownership.
func (p *Plugin) GetRPCClient() any {
	return p.RPCClient
}

// SetDisabled marks the plugin disabled without stopping its process.
func (p *Plugin) SetDisabled() {
	p.Enabled = false
}

// String returns the plugin's identifier.
func (p *Plugin) String() string {
	return p.ID
}

// IsRunning reports the stored process state without probing the process.
func (p *Plugin) IsRunning() bool {
	return p.Running
}

// ToInfo converts a legacy Plugin to a PluginInfo for API responses.
func (p *Plugin) ToInfo() PluginInfo {
	caps := make([]Capability, 0, len(p.Capabilities))
	for _, c := range p.Capabilities {
		caps = append(caps, c.ToCapability())
	}
	phase := p.Phase
	if phase == "" {
		switch {
		case p.Running:
			phase = "Running"
		case p.Loading:
			phase = "Starting"
		case p.LoadError != "":
			phase = "Failed"
		default:
			phase = "Installed"
		}
	}
	lastErr := p.LastError
	if lastErr == "" {
		lastErr = p.LoadError
	}
	return PluginInfo{
		ID:           p.ID,
		Metadata:     p.Metadata,
		Phase:        phase,
		Enabled:      p.Enabled,
		DevMode:      p.DevMode,
		DevPath:      p.DevPath,
		Capabilities: caps,
		LastError:    lastErr,
	}
}

// LoadPluginMetadata loads the metadata for a plugin from the given path.
//
// The plugin.yaml it opens is closed before the function returns, on every
// path: Windows refuses to rename or remove a plugin's directory while a file
// inside it is open, and waiting for the garbage collector to finalize the
// file would leave an update or an uninstall failing until it happens to run.
func LoadPluginMetadata(path string) (config.PluginMeta, error) {
	configFile, err := os.Open(path + "/plugin.yaml")
	if err != nil {
		return config.PluginMeta{}, fmt.Errorf("error loading plugin config file: %w", err)
	}

	return decodePluginMetadata(configFile)
}

// decodePluginMetadata decodes the manifest from configFile and closes it. A
// failure to close is returned only when the decode itself succeeded, so it
// never hides the reason the manifest could not be read.
func decodePluginMetadata(configFile io.ReadCloser) (settings config.PluginMeta, err error) {
	defer func() {
		if closeErr := configFile.Close(); closeErr != nil && err == nil {
			settings, err = config.PluginMeta{}, fmt.Errorf("error closing plugin config file: %w", closeErr)
		}
	}()

	if err = yaml.NewDecoder(configFile).Decode(&settings); err != nil {
		return config.PluginMeta{}, fmt.Errorf("error parsing plugin config file: %w", err)
	}

	return settings, nil
}

// LoadPluginMarkdown loads the plugin markdown from the filesystem. Like
// LoadPluginMetadata, it closes the README.md it opens before it returns.
func LoadPluginMarkdown(path string) (string, error) {
	mdFile, err := os.Open(path + "/README.md")
	if err != nil {
		return "", fmt.Errorf("error loading plugin markdown file: %w", err)
	}

	return readPluginMarkdown(mdFile)
}

// readPluginMarkdown reads all of mdFile and closes it. A failure to close is
// returned only when the read itself succeeded.
func readPluginMarkdown(mdFile io.ReadCloser) (markdown string, err error) {
	defer func() {
		if closeErr := mdFile.Close(); closeErr != nil && err == nil {
			markdown, err = "", fmt.Errorf("error closing plugin markdown file: %w", closeErr)
		}
	}()

	md, err := io.ReadAll(mdFile)
	if err != nil {
		return "", fmt.Errorf("error reading plugin markdown file: %w", err)
	}

	return string(md), nil
}
