package config

import (
	"encoding/json"
	strictJSON "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/hashicorp/go-plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/theme"
	"gopkg.in/yaml.v3"
)

// PluginMetaFormat selects the serialized format of a plugin manifest.
type PluginMetaFormat int

const (
	// PluginMetaFormatYAML is the YAML format for a plugin config.
	PluginMetaFormatYAML PluginMetaFormat = iota
	// PluginMetaFormatJSON is the JSON format for a plugin config.
	PluginMetaFormatJSON
)

// PluginMeta is the plugin description file located at the root of a plugin.
type PluginMeta struct {
	ID                 string             `json:"id"                   yaml:"id"`
	Version            string             `json:"version"              yaml:"version"`
	Name               string             `json:"name"                 yaml:"name"`
	Icon               string             `json:"icon"                 yaml:"icon"`
	IconURL            string             `json:"icon_url"             yaml:"icon_url,omitempty"`
	Description        string             `json:"description"          yaml:"description"`
	Repository         string             `json:"repository"           yaml:"repository"`
	Website            string             `json:"website"              yaml:"website"`
	Category           string             `json:"category"             yaml:"category,omitempty"`
	License            string             `json:"license"              yaml:"license,omitempty"`
	Markdown           string             `json:"-"                    yaml:"-"`
	Author             *PluginAuthor      `json:"author,omitempty"     yaml:"author,omitempty"`
	Maintainers        []PluginMaintainer `json:"maintainers"          yaml:"maintainers"`
	Tags               []string           `json:"tags"                 yaml:"tags"`
	Dependencies       []string           `json:"dependencies"         yaml:"dependencies"`
	Capabilities       []string           `json:"capabilities"         yaml:"capabilities"`
	Accent             PluginTheme        `json:"accent"               yaml:"accent"`
	Components         PluginComponents   `json:"components"           yaml:"components"`
	SchemaVersion      int                `json:"schema_version"       yaml:"schema_version,omitempty"`
	SDKProtocolVersion int                `json:"sdk_protocol_version" yaml:"sdk_protocol_version,omitempty"`
	Exports            *ExportsSpec       `json:"exports,omitempty" yaml:"exports,omitempty"`
	Requires           *RequiresSpec      `json:"requires,omitempty" yaml:"requires,omitempty"`
	// Visuals lists the declarative visual packs the plugin ships. A plugin may
	// ship packs and nothing else: no binary and no UI.
	Visuals *VisualsSpec `json:"visuals,omitempty" yaml:"visuals,omitempty"`
	// Checks lists declarative check packs evaluated by the host.
	Checks *ChecksSpec `json:"checks,omitempty" yaml:"checks,omitempty"`
	// Themes lists declarative appearance theme families, separate from Accent branding.
	Themes *ThemesSpec `json:"themes,omitempty" yaml:"themes,omitempty"`
	// Roles declares plugin-owned colors that a window theme can override.
	Roles []PluginRole `json:"roles,omitempty" yaml:"roles,omitempty"`
	// StateIsolation is inspectable before launch; only a trusted builder's
	// attestation may authorize isolated startup, never self-asserted YAML.
	StateIsolation *StateIsolationProvenance `json:"state_isolation,omitempty" yaml:"state_isolation,omitempty"`
	// Telemetry declares the backend's registry fragment and what the plugin's
	// pages may record. The host drops page telemetry it does not declare.
	Telemetry *TelemetrySpec `json:"telemetry,omitempty" yaml:"telemetry,omitempty"`
}

// VisualsSpec lists the declarative visual packs a plugin ships. Each entry is
// a pack file path relative to the plugin bundle root; the host validates them.
type VisualsSpec struct {
	Packs []string `json:"packs,omitempty" yaml:"packs,omitempty"`
}

// ThemesSpec lists theme family file paths relative to the plugin bundle root.
type ThemesSpec = theme.ThemesSpec

// PluginRole declares a plugin-owned color that themes can override.
type PluginRole = theme.PluginRole

func (m *PluginMeta) validateDataDeclarations() error {
	if err := m.Telemetry.validate(m.ID, m.Capabilities); err != nil {
		return err
	}
	hasThemes := slices.Contains(m.Capabilities, theme.Capability)
	if err := theme.ValidateDeclarations(m.ID, hasThemes, m.Themes, m.Roles); err != nil {
		return err
	}
	hasChecks := slices.Contains(m.Capabilities, ChecksCapability)
	if err := m.Checks.validate(hasChecks); err != nil {
		return err
	}
	if !hasThemes && !hasChecks {
		return nil
	}

	onlyData := true
	for i, capability := range m.Capabilities {
		if slices.Contains(m.Capabilities[:i], capability) {
			return fmt.Errorf("duplicate capability %q", capability)
		}
		switch capability {
		case theme.Capability, "visuals", ChecksCapability:
			continue
		case "ui":
		default:
			if !isBackendCapability(capability) {
				return fmt.Errorf("unknown capability %q", capability)
			}
		}
		onlyData = false
	}
	if onlyData && m.Requires != nil && len(m.Requires.Connections) > 0 {
		if hasThemes {
			return errors.New("data-only themes cannot declare requires.connections")
		}
		return errors.New("data-only checks cannot declare requires.connections")
	}
	return nil
}

// HasUICapabilities checks if the plugin has UI capabilities.
func (m *PluginMeta) HasUICapabilities() bool {
	return slices.Contains(m.Capabilities, "ui")
}

// HasBackendCapabilities checks if the plugin has any backend capabilities.
func (m *PluginMeta) HasBackendCapabilities() bool {
	return slices.ContainsFunc(m.Capabilities, isBackendCapability)
}

func isBackendCapability(capability string) bool {
	switch capability {
	case "resource", "exec", "networker", "settings", "log", "log.v2", "metric", "tools", "credential":
		return true
	default:
		return false
	}
}

// PluginMaintainer identifies a contact responsible for maintaining the plugin.
type PluginMaintainer struct {
	Name  string `json:"name"  yaml:"name"`
	Email string `json:"email" yaml:"email"`
}

// PluginAuthor identifies the original author and optional contact links.
type PluginAuthor struct {
	Name  string `json:"name"  yaml:"name"`
	Email string `json:"email" yaml:"email,omitempty"`
	URL   string `json:"url"   yaml:"url,omitempty"`
}

// PluginThemeColors defines the plugin's primary, secondary, and tertiary accent colors.
type PluginThemeColors struct {
	Primary   string `json:"primary"   yaml:"primary"`
	Secondary string `json:"secondary" yaml:"secondary"`
	Tertiary  string `json:"tertiary"  yaml:"tertiary"`
}

// PluginTheme supplies the plugin's branding colors, not a window theme.
type PluginTheme struct {
	Colors PluginThemeColors `json:"colors" yaml:"colors"`
}

// PluginComponents declares frontend components associated with resource views.
type PluginComponents struct {
	Resource []PluginResourceComponent `json:"resource" yaml:"resource"`
}

// PluginComponentArea selects the host surface where a resource component appears.
type PluginComponentArea string

const (
	// PluginComponentAreaEditor places a component in the resource editor.
	PluginComponentAreaEditor PluginComponentArea = "EDITOR"
	// PluginComponentAreaSidebar places a component in the resource sidebar.
	PluginComponentAreaSidebar PluginComponentArea = "SIDEBAR"
)

// PluginResourceComponent binds a named frontend extension to resource types and a host surface.
type PluginResourceComponent struct {
	Name           string              `json:"name"      yaml:"name"`
	Plugin         string              `json:"plugin"    yaml:"plugin"`
	Area           PluginComponentArea `json:"area"      yaml:"area"`
	Resources      []string            `json:"resources" yaml:"resources"`
	ExtensionPoint string              `json:"extension" yaml:"extension"`
}

const retiredThemeBranding = `plugin manifest key "theme" has been renamed to "accent"`

func yamlStringList(node *yaml.Node) bool {
	if node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	if node.Kind != yaml.SequenceNode {
		return false
	}
	for _, item := range node.Content {
		if item.ShortTag() != "!!str" {
			return false
		}
	}
	return true
}

func copyYAMLMapping[T any](current *T) *T {
	if current == nil {
		return nil
	}
	value := *current
	return &value
}

// UnmarshalYAML checks the shape of data declarations and rejects retired branding.
// Use Validate to check declarations against the plugin ID and capabilities.
func (m *PluginMeta) UnmarshalYAML(node *yaml.Node) error {
	// yaml.v3 skips null when decoding a typed field. Read the nodes so null
	// cannot erase a malformed declaration, and YAML merges cannot hide one.
	var fields struct {
		Theme        yaml.Node `yaml:"theme"`
		Checks       yaml.Node `yaml:"checks"`
		Themes       yaml.Node `yaml:"themes"`
		Roles        yaml.Node `yaml:"roles"`
		Capabilities yaml.Node `yaml:"capabilities"`
	}
	if err := node.Decode(&fields); err != nil {
		return err
	}
	if fields.Theme.Kind != 0 {
		return errors.New(retiredThemeBranding)
	}
	if fields.Themes.Kind != 0 && fields.Themes.Kind != yaml.MappingNode {
		return errors.New("themes must contain only a families list")
	}
	if fields.Checks.Kind != 0 && fields.Checks.Kind != yaml.MappingNode {
		return errors.New("checks must contain only a packs list")
	}
	if (fields.Themes.Kind != 0 || fields.Checks.Kind != 0) &&
		fields.Capabilities.Kind != 0 && !yamlStringList(&fields.Capabilities) {
		return errors.New("capabilities must be a list of strings")
	}
	if fields.Roles.Kind != 0 && fields.Roles.Kind != yaml.SequenceNode {
		return errors.New("roles must be a list")
	}
	for _, role := range fields.Roles.Content {
		if role.ShortTag() == "!!null" {
			return errors.New("role must be a mapping")
		}
	}
	type plain PluginMeta
	next := plain(*m)
	next.Capabilities, next.Checks, next.Themes, next.Roles = nil, nil, nil, nil
	// yaml.v3 replaces slices but fills existing mappings in place. Keep their
	// defaults without writing through to m before decoding and Load validation succeed.
	next.Author = copyYAMLMapping(m.Author)
	next.Exports = copyYAMLMapping(m.Exports)
	if next.Exports != nil {
		next.Exports.Connections = copyYAMLMapping(m.Exports.Connections)
	}
	next.Requires = copyYAMLMapping(m.Requires)
	next.Visuals = copyYAMLMapping(m.Visuals)
	next.StateIsolation = copyYAMLMapping(m.StateIsolation)
	next.Telemetry = copyYAMLMapping(m.Telemetry)
	if err := node.Decode(&next); err != nil {
		return err
	}
	*m = PluginMeta(next)
	return nil
}

// UnmarshalJSON checks the shape of data declarations and rejects retired branding.
// Use Validate to check declarations against the plugin ID and capabilities.
func (m *PluginMeta) UnmarshalJSON(data []byte) error {
	if string(data) == jsonNull {
		return errors.New("plugin manifest must be an object")
	}
	type plain PluginMeta
	next := plain(*m)
	next.Capabilities = nil
	next.Telemetry = copyYAMLMapping(m.Telemetry)
	wire := struct {
		*plain
		Theme     json.RawMessage              `json:"theme"`
		Checks    checksJSONField              `json:"checks,case:strict"`
		Telemetry telemetryJSONField           `json:"telemetry,case:strict"`
		Themes    themeJSONField[*ThemesSpec]  `json:"themes"`
		Roles     themeJSONField[[]PluginRole] `json:"roles"`
	}{plain: &next}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if wire.Theme != nil {
		return errors.New(retiredThemeBranding)
	}
	next.Checks, next.Themes, next.Roles = wire.Checks.value, wire.Themes.value, wire.Roles.value
	if wire.Telemetry.seen {
		next.Telemetry = wire.Telemetry.value
	}
	*m = PluginMeta(next)
	return nil
}

type themeJSONField[T any] struct {
	value T
}

func (f *themeJSONField[T]) UnmarshalJSON(data []byte) error {
	if string(data) == jsonNull {
		return errors.New("theme declarations must not be null")
	}
	return strictJSON.Unmarshal(data, &f.value, strictJSON.RejectUnknownMembers(true))
}

// Load decodes one YAML manifest and validates its data declarations.
// Capabilities, checks, themes, and roles must come from the same document.
func (m *PluginMeta) Load(reader io.Reader) error {
	decoder := yaml.NewDecoder(reader)
	var document, extra yaml.Node
	if err := decoder.Decode(&document); err != nil {
		return err
	}
	err := decoder.Decode(&extra)
	switch {
	case err == nil:
		return errors.New("unexpected second YAML document")
	case !errors.Is(err, io.EOF):
		return err
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return errors.New("plugin manifest must be a mapping")
	}
	next := *m
	if err := document.Decode(&next); err != nil {
		return err
	}
	if err = next.validateDataDeclarations(); err != nil {
		return err
	}
	*m = next
	return nil
}

// LoadMarkdown loads a plugin Markdown file from a given path (if it exists)
// into the plugin config.
func (m *PluginMeta) LoadMarkdown(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()

	markdown, err := io.ReadAll(file)
	if err != nil {
		return err
	}
	m.Markdown = string(markdown)
	return nil
}

// GenerateHandshakeConfig generates a handshake config for the plugin.
// The magic cookie value uses only the plugin ID (not version) so that
// version bumps don't force binary rebuilds just for the handshake.
// Version negotiation is handled by the PluginLifecycle.GetInfo() RPC.
func (m *PluginMeta) GenerateHandshakeConfig() plugin.HandshakeConfig {
	if m.ID == "" {
		panic("plugin ID must be set")
	}

	return plugin.HandshakeConfig{
		ProtocolVersion:  1,
		MagicCookieKey:   "OMNIVIEW",
		MagicCookieValue: m.ID,
	}
}
