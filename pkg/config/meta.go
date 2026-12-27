package config

import (
	"cmp"
	"encoding/json"
	strictJSON "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/omniviewdev/plugin-sdk/internal/manifestschema"
	"github.com/omniviewdev/plugin-sdk/pkg/ident"
	"github.com/omniviewdev/plugin-sdk/pkg/theme"
	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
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
	ID           string             `json:"id"                 yaml:"id"`
	Version      string             `json:"version"            yaml:"version"`
	Name         string             `json:"name"               yaml:"name"`
	Icon         string             `json:"icon"               yaml:"icon"`
	IconURL      string             `json:"icon_url"           yaml:"icon_url,omitempty"`
	Description  string             `json:"description"        yaml:"description"`
	Repository   string             `json:"repository"         yaml:"repository"`
	Website      string             `json:"website"            yaml:"website"`
	Category     string             `json:"category"           yaml:"category,omitempty"`
	License      string             `json:"license"            yaml:"license,omitempty"`
	Author       *PluginAuthor      `json:"author,omitempty"   yaml:"author,omitempty"`
	Maintainers  []PluginMaintainer `json:"maintainers"        yaml:"maintainers"`
	Tags         []string           `json:"tags"               yaml:"tags"`
	Capabilities []string           `json:"capabilities"       yaml:"capabilities"`
	Accent       PluginTheme        `json:"accent"             yaml:"accent"`
	Exports      *ExportsSpec       `json:"exports,omitempty"  yaml:"exports,omitempty"`
	Requires     *RequiresSpec      `json:"requires,omitempty" yaml:"requires,omitempty"`
	// Visuals lists the declarative visual packs the plugin ships. A plugin may
	// ship packs and nothing else: no binary and no UI.
	Visuals *VisualsSpec `json:"visuals,omitempty" yaml:"visuals,omitempty"`
	// Checks lists declarative check packs evaluated by the host.
	Checks *ChecksSpec `json:"checks,omitempty" yaml:"checks,omitempty"`
	// Views lists the view files the plugin ships: the Overview of a type, written as data. It needs the views
	// capability, and the capability needs it.
	Views *ViewsSpec `json:"views,omitempty" yaml:"views,omitempty"`
	// Themes lists declarative appearance theme families, separate from Accent branding.
	Themes *ThemesSpec `json:"themes,omitempty" yaml:"themes,omitempty"`
	// Agent lists the instructions, prompts and skills the plugin ships for
	// agents, by path under agent/. It needs the agent capability, and the
	// capability needs it.
	Agent *AgentSpec `json:"agent,omitempty" yaml:"agent,omitempty"`
	// Roles declares plugin-owned colors that a window theme can override.
	Roles []PluginRole `json:"roles,omitempty" yaml:"roles,omitempty"`
	// StateIsolation is inspectable before launch; only a trusted builder's
	// attestation may authorize isolated startup, never self-asserted YAML.
	StateIsolation *StateIsolationProvenance `json:"state_isolation,omitempty" yaml:"state_isolation,omitempty"`
	// Telemetry declares the backend's registry fragment and what the plugin's
	// pages may record. The host drops page telemetry it does not declare.
	Telemetry *TelemetrySpec `json:"telemetry,omitempty" yaml:"telemetry,omitempty"`
	// MinIDEVersion is the oldest Omniview that runs the plugin, such as
	// 0.37.0. A host that is older refuses to install or start it.
	MinIDEVersion string `json:"min_ide_version,omitempty" yaml:"min_ide_version,omitempty"`
}

// releaseVersion is a release of Omniview: three numbers and nothing else, since a host shows it to a person.
var releaseVersion = regexp.MustCompile(`^(0|[1-9]\d{0,5})\.(0|[1-9]\d{0,5})\.(0|[1-9]\d{0,5})$`)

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
	_, err := m.validateDataDeclarationsAt()
	return err
}

// validateDataDeclarationsAt is validateDataDeclarations with the key path of the
// declaration that it refuses, for a caller that reports the path and not the
// error text, which can quote a manifest value.
func (m *PluginMeta) validateDataDeclarationsAt() (string, error) {
	if m.MinIDEVersion != "" && !releaseVersion.MatchString(m.MinIDEVersion) {
		return "min_ide_version", errors.New(
			`plugin.yaml: min_ide_version must be a version such as "0.37.0" (at min_ide_version)`)
	}
	if err := m.Telemetry.validate(m.ID, m.Capabilities); err != nil {
		return "telemetry", err
	}
	if err := capability.Validate(m.Capabilities); err != nil {
		return pathCapabilities, err
	}
	hasThemes := m.hasCapability(capability.Themes)
	if err := theme.ValidateDeclarations(m.ID, hasThemes, m.Themes, m.Roles); err != nil {
		return "themes/roles", err
	}
	hasChecks := m.hasCapability(capability.Checks)
	if err := m.Checks.validate(hasChecks); err != nil {
		return "checks", err
	}
	hasAgent := m.hasCapability(capability.Agent)
	if err := m.Agent.validate(hasAgent, m.ID); err != nil {
		return "agent", err
	}
	hasViews := m.hasCapability(capability.Views)
	if err := m.Views.validate(hasViews); err != nil {
		return "views", err
	}
	if !hasThemes && !hasChecks && !hasAgent && !hasViews {
		return "", nil
	}

	if m.IsDataOnly() && m.Requires != nil && len(m.Requires.Connections) > 0 {
		switch {
		case hasViews:
			return pathRequiresConnections, errors.New("data-only views cannot declare requires.connections")
		case hasAgent:
			return pathRequiresConnections, errors.New("data-only agent cannot declare requires.connections")
		case hasChecks:
			return m.validateCheckRequiresAt()
		default:
			return pathRequiresConnections, errors.New("data-only themes cannot declare requires.connections")
		}
	}
	return "", nil
}

// releaseBefore reports whether version names no release, or one before than.
func releaseBefore(version, than string) bool {
	numbers, others := releaseVersion.FindStringSubmatch(version), releaseVersion.FindStringSubmatch(than)
	// No number has a leading zero, so a longer one is greater.
	return numbers == nil || slices.CompareFunc(numbers[1:], others[1:], func(a, b string) int {
		return cmp.Or(cmp.Compare(len(a), len(b)), strings.Compare(a, b))
	}) < 0
}

// checkRequiresRelease is the first Omniview that installs a data-only plugin whose checks require connections.
const checkRequiresRelease = "0.37.0"

// validateCheckRequiresAt holds a data-only plugin with checks to what the host does for it: it runs the checks on what
// the owner lends, so the plugin asks to read and never to change, and names a release that knows this.
func (m *PluginMeta) validateCheckRequiresAt() (string, error) {
	for _, requirement := range m.Requires.Connections {
		for _, grant := range requirement.AsGrants() {
			if slices.ContainsFunc(grant.Operations, func(op string) bool {
				return op != operationCatalog && op != operationGet && op != operationEnumerate
			}) {
				return pathRequiresConnections, errors.New(
					"data-only checks require connections to read only: catalog, get or enumerate")
			}
		}
	}
	if releaseBefore(m.MinIDEVersion, checkRequiresRelease) {
		return "min_ide_version", errors.New("plugin.yaml: data-only checks that require connections need " +
			`min_ide_version "` + checkRequiresRelease + `" or later (at min_ide_version)`)
	}
	return "", nil
}

func (m PluginMeta) hasCapability(c capability.Capability) bool {
	for _, name := range m.Capabilities {
		if name == string(c) {
			return true
		}
	}
	return false
}

// HasUICapabilities checks if the plugin has UI capabilities.
func (m PluginMeta) HasUICapabilities() bool {
	return m.hasCapability(capability.UI)
}

// HasBackendCapabilities checks if the plugin has any backend capabilities.
func (m PluginMeta) HasBackendCapabilities() bool {
	return capability.HasBackend(m.Capabilities)
}

// IsDataOnly reports whether the plugin ships declarations and nothing that
// runs: the capability list is not empty and every name is a data capability.
// It is the one data-only test; an empty or unknown list is not data-only.
func (m PluginMeta) IsDataOnly() bool {
	if len(m.Capabilities) == 0 {
		return false
	}
	for _, name := range m.Capabilities {
		if !capability.Capability(name).IsData() {
			return false
		}
	}
	return true
}

// DeclaresThemes reports whether the plugin lists the themes capability.
func (m PluginMeta) DeclaresThemes() bool {
	return m.hasCapability(capability.Themes)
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

// manifestKeys is the one key table of plugin.yaml: the strict decode walks a
// document against it and schema/plugin/v1.json is generated from it.
//
//nolint:gochecknoglobals // Derived once, read-only.
var manifestKeys = sync.OnceValue(func() *manifestschema.Table {
	return manifestschema.NewTable(reflect.TypeFor[PluginMeta]())
})

func yamlStringList(node *yaml.Node) bool {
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
// It is strict: a key that is not in the manifest's key table fails with its path
// and line. Use Validate to check declarations against the plugin ID and capabilities.
//
// Load is the only strict entry point for untrusted input: yaml.v3 does not call
// this method for a root mapping tagged !!null, so a direct yaml.Unmarshal into a
// PluginMeta can skip the check. Load walks the root node itself and refuses it.
func (m *PluginMeta) UnmarshalYAML(node *yaml.Node) error {
	if err := checkManifest(node); err != nil {
		return err
	}
	return m.decodeManifest(node)
}

// Keep the same diagnostic for every path but let hosts distinguish a rejected
// telemetry block with errors.Is, including failures before typed decoding.
type telemetryYAMLError struct{ error }

func (e telemetryYAMLError) Unwrap() []error { return []error{ErrInvalidTelemetry, e.error} }

func checkManifest(node *yaml.Node) error {
	key, err := manifestKeys().CheckTolerating(node, toleratedRetiredValue)
	if err == nil {
		return nil
	}
	if errors.Is(err, manifestschema.ErrUnknownKey) {
		if sentence, retired := RetiredKey(key); retired {
			return retiredKeyError(node, key, sentence)
		}
	}
	return manifestError(key, err)
}

// manifestError is a refusal of the walk under the top-level key.
func manifestError(key string, err error) error {
	err = fmt.Errorf("plugin.yaml: %w", err)
	if key == "telemetry" {
		return telemetryYAMLError{err}
	}
	return err
}

// yaml.v3 skips null when decoding typed fields. Check declaration shapes
// directly on the already checked nodes before filling in defaults.
func checkDeclarationShapes(node *yaml.Node) error {
	for i := 0; i < len(node.Content); i += 2 {
		value := node.Content[i+1]
		switch node.Content[i].Value {
		case "themes":
			if value.Kind != yaml.MappingNode {
				return errors.New("themes must contain only a families list")
			}
		case "checks":
			if value.Kind != yaml.MappingNode {
				return errors.New("checks must contain only a packs list")
			}
		case "views":
			if value.Kind != yaml.MappingNode {
				return errViewsShape
			}
		case "agent":
			if err := checkAgentShape(value); err != nil {
				return err
			}
		case "capabilities":
			if !yamlStringList(value) {
				return errors.New("capabilities must be a list of strings")
			}
		case "roles":
			if err := checkRoles(value); err != nil {
				return err
			}
		case "requires":
			if err := checkRequirementShapes(value); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkRequirementShapes holds the lists of requires.connections to what is written. yaml.v3 reads a list without
// its null items and a null list as none, so that `resource_types: [null, a]` would ask for a, and `grants: null`
// beside the short form would be the short form. None of these says what its author meant.
func checkRequirementShapes(requires *yaml.Node) error {
	connections := valueOf(requires, "connections")
	if connections == nil || nullNode(connections) {
		return nil
	}
	for _, requirement := range connections.Content {
		if err := checkRequirementShape(requirement); err != nil {
			return err
		}
	}
	return nil
}

// checkRequirementShape is checkRequirementShapes of one entry, in whichever form it is written.
func checkRequirementShape(requirement *yaml.Node) error {
	if requirement.Kind != yaml.MappingNode {
		return errors.New("requires.connections must be a list of mappings")
	}
	grants := valueOf(requirement, "grants")
	if grants == nil {
		return checkGrantLists(requirement)
	}
	if valueOf(requirement, "operations") != nil || valueOf(requirement, "resource_types") != nil {
		return errors.New("a connection requirement holds grants, or operations and resource_types, never both")
	}
	if grants.Kind != yaml.SequenceNode {
		return errors.New("requires.connections grants must be a list")
	}
	for _, grant := range grants.Content {
		if grant.Kind != yaml.MappingNode {
			return errors.New("requires.connections grants must be a list of mappings")
		}
		if err := checkGrantLists(grant); err != nil {
			return err
		}
	}
	return nil
}

// checkGrantLists refuses a list of a grant that is written and is not a list of values.
func checkGrantLists(grant *yaml.Node) error {
	for _, key := range []string{"operations", "resource_types"} {
		if list := valueOf(grant, key); list != nil && !yamlStringList(list) {
			return fmt.Errorf("requires.connections %s must be a list of strings", key)
		}
	}
	return nil
}

// valueOf is the value of a key of a mapping, or nil where the node is no mapping or has no such key.
func valueOf(mapping *yaml.Node, key string) *yaml.Node {
	if mapping.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i+1]
		}
	}
	return nil
}

func checkRoles(value *yaml.Node) error {
	if value.Kind != yaml.SequenceNode {
		return errors.New("roles must be a list")
	}
	for _, role := range value.Content {
		if role.Kind != yaml.MappingNode {
			return errors.New("role must be a mapping")
		}
	}
	return nil
}

func (m *PluginMeta) decodeManifest(node *yaml.Node) error {
	if err := checkDeclarationShapes(node); err != nil {
		return err
	}
	type plain PluginMeta
	next := plain(*m)
	next.Capabilities, next.Checks, next.Themes, next.Roles, next.Agent, next.Views = nil, nil, nil, nil, nil, nil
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
		if mismatch, ok := errors.AsType[*yaml.TypeError](err); ok {
			diagnostic := yamlDiagnostic(mismatch.Errors[0], "cannot unmarshal field")
			if errors.Is(err, ErrInvalidTelemetry) {
				return telemetryYAMLError{diagnostic}
			}
			return diagnostic
		}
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
	// JSON fills what a pointer and the elements of a slice already hold: a connection of an earlier read would keep
	// what the new one does not say.
	next.Capabilities, next.Exports, next.Requires = nil, nil, nil
	next.Telemetry = copyYAMLMapping(m.Telemetry)
	wire := struct {
		*plain
		Theme     json.RawMessage              `json:"theme"`
		Checks    checksJSONField              `json:"checks,case:strict"`
		Agent     agentJSONField               `json:"agent"`
		Views     viewsJSONField               `json:"views,case:strict"`
		Telemetry telemetryJSONField           `json:"telemetry,case:strict"`
		Themes    themeJSONField[*ThemesSpec]  `json:"themes"`
		Roles     themeJSONField[[]PluginRole] `json:"roles"`
	}{plain: &next}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if wire.Theme != nil {
		return errors.New(retiredKeys["theme"].sentence)
	}
	next.Checks, next.Themes, next.Roles = wire.Checks.value, wire.Themes.value, wire.Roles.value
	next.Agent, next.Views = wire.Agent.value, wire.Views.value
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

// yaml.v3 diagnostics can quote values and unresolved alias names. Retain
// only a numeric line when the parser supplied one.
func yamlDiagnostic(message, reason string) error {
	prefix := strings.TrimPrefix(message, "yaml: ")
	if rest, ok := strings.CutPrefix(prefix, "line "); ok {
		number, _, _ := strings.Cut(rest, ":")
		if line, err := strconv.Atoi(number); err == nil {
			return fmt.Errorf("plugin.yaml: line %d: %s (at $)", line, reason)
		}
	}
	return fmt.Errorf("plugin.yaml: %s (at $)", reason)
}

// ErrInvalidPluginID matches the error that [PluginMeta.Load] returns for an id
// that [ident.CheckPluginID] refuses. A caller that words the refusal itself
// maps this error; the text of the error is the rule's sentence and holds no id.
var ErrInvalidPluginID = errors.New("invalid plugin id")

// ErrReservedPluginID also matches the error for the id that the host keeps for
// itself ([ident.HostPlugin]), which every other id error does not.
var ErrReservedPluginID = errors.New("reserved plugin id")

// pluginIDError is the error of an id that the id rule refuses. Its text is
// "plugin.yaml: id: " and the rule's fixed sentence.
type pluginIDError struct {
	cause    error
	reserved bool
}

func (e pluginIDError) Error() string { return "plugin.yaml: id: " + e.cause.Error() }

func (e pluginIDError) Unwrap() []error {
	if e.reserved {
		return []error{ErrInvalidPluginID, ErrReservedPluginID, e.cause}
	}
	return []error{ErrInvalidPluginID, e.cause}
}

// Load decodes one YAML manifest, checks its id against [ident.CheckPluginID]
// and validates its data declarations. Capabilities, checks, themes, and roles
// must come from the same document. Load is the one decoder of a manifest:
// every reader goes through it, and a test fails on any other decode into a
// PluginMeta. UnmarshalJSON is lenient and does not check the id.
func (m *PluginMeta) Load(reader io.Reader) error {
	return m.load(reader, checkManifest)
}

// LoadRunning is Load for the process of an installed plugin reading its own manifest. A key that this SDK does not
// know, at any depth, and a capability that it does not know are left out instead of refused, and answered by their key
// paths, the capability as capabilities[<name>]: a newer packager or host may have written them. A host and
// `ov plugin pack` use Load.
func (m *PluginMeta) LoadRunning(reader io.Reader) ([]string, error) {
	var ignored []string
	err := m.load(reader, func(root *yaml.Node) error {
		pruned, key, err := manifestKeys().Prune(root, toleratedRetiredValue)
		ignored = pruned
		if err != nil {
			return manifestError(key, err)
		}
		ignored = append(ignored, pruneCapabilities(root)...)
		return nil
	})
	return ignored, err
}

// capabilityForm is a name that is fit to be said of a capability that is not known.
var capabilityForm = regexp.MustCompile(`^[a-z][a-z0-9._-]{0,63}$`)

// pruneCapabilities takes out of the manifest's capabilities the names that this SDK does not have, and answers each by
// its key path. A name that is not fit to be said is *. An entry that is no text stays, and is refused as Load does.
func pruneCapabilities(root *yaml.Node) []string {
	var pruned []string
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value != pathCapabilities {
			continue
		}
		list := root.Content[i+1]
		list.Content = slices.DeleteFunc(list.Content, func(entry *yaml.Node) bool {
			if entry.Kind != yaml.ScalarNode || entry.ShortTag() != yamlStrTag {
				return false
			}
			if _, known := capability.Parse(entry.Value); known {
				return false
			}
			name := "*"
			if capabilityForm.MatchString(entry.Value) {
				name = entry.Value
			}
			pruned = append(pruned, pathCapabilities+"["+name+"]")
			return true
		})
	}
	return pruned
}

func (m *PluginMeta) load(reader io.Reader, check func(*yaml.Node) error) error {
	decoder := yaml.NewDecoder(reader)
	var document, extra yaml.Node
	if err := decoder.Decode(&document); err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("plugin.yaml: line 1: plugin manifest must be a mapping (at $)")
		}
		return yamlDiagnostic(err.Error(), "invalid YAML")
	}
	// Do not dispatch through document.Decode: yaml.v3 skips UnmarshalYAML
	// entirely for a mapping tagged !!null.
	root := document.Content[0]
	if err := check(root); err != nil {
		return err
	}
	err := decoder.Decode(&extra)
	switch {
	case err == nil:
		return fmt.Errorf("plugin.yaml: line %d: unexpected second YAML document (at $)", extra.Line)
	case !errors.Is(err, io.EOF):
		return yamlDiagnostic(err.Error(), "invalid YAML")
	}
	next := *m
	// A reload keeps the other fields of the value, but the id is the one field a
	// manifest must give itself: a missing or null id is not the previous one.
	next.ID = ""
	if err = next.decodeManifest(root); err != nil {
		return err
	}
	// The id rule is pkg/ident's, so every reader of a manifest refuses the ids
	// that the host refuses. The sentence is the rule's own and never holds the id.
	if err = ident.CheckPluginID(next.ID); err != nil {
		return pluginIDError{cause: err, reserved: ident.ReservedPluginID(next.ID)}
	}
	if err = next.validateDataDeclarations(); err != nil {
		return err
	}
	*m = next
	return nil
}
