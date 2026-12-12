package config_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

func TestThemeManifestDeclaration(t *testing.T) {
	for _, tc := range []struct {
		name string
		yaml string
	}{
		{"families without capability", "themes: {families: [themes/arctic.theme.json]}\n"},
		{"empty section without capability", "themes: {}\n"},
		{"capability without section", "capabilities: [themes]\n"},
		{"capability without families", "capabilities: [themes]\nthemes: {}\n"},
		{"capability with empty families", "capabilities: [themes]\nthemes: {families: []}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var loaded, decoded config.PluginMeta
			require.Error(t, loaded.Load(strings.NewReader(tc.yaml)))
			require.NoError(t, yaml.Unmarshal([]byte(tc.yaml), &decoded))
			require.Error(t, decoded.Validate())
		})
	}
}

func TestThemeManifestRejectsMalformedDeclarations(t *testing.T) {
	for _, input := range []string{
		"themes: null",
		"themes: {families: null}",
		"themes: {families: [themes/arctic.theme.json, null]}",
		"themes: {families: [themes/arctic.theme.json], files: []}",
		"capabilities: [themes, null]\nthemes: {families: [themes/arctic.theme.json]}",
		"roles: null",
		"roles: [null]",
		"roles: [{id: retrying, refines: status-progress, default: {dark: null}}]",
		"base: &base {roles: null}\n<<: *base",
	} {
		var meta config.PluginMeta
		require.Error(t, yaml.Unmarshal([]byte(input), &meta), input)
		require.Error(t, meta.Load(strings.NewReader(input)), input)
	}
	for _, input := range []string{
		`{"themes":null}`,
		`{"themes":{"families":["themes/arctic.theme.json"],"files":[]}}`,
		`{"roles":null}`,
		`{"roles":[{"id":"retrying","refines":"status-progress","label":"Retrying"}]}`,
	} {
		var meta config.PluginMeta
		require.Error(t, json.Unmarshal([]byte(input), &meta), input)
	}
}

func TestThemeManifestCapabilityPolicy(t *testing.T) {
	const manifest = "id: example\nthemes: {families: [themes/arctic.theme.json]}\n"
	const connections = "requires:\n  connections:\n    - plugin: owner\n      operations: [get]\n      resource_types: [widgets]\n"
	for _, tc := range []struct{ name, extra, want string }{
		{"duplicate capability", "capabilities: [themes, themes]\n", `duplicate capability "themes"`},
		{"unknown capability", "capabilities: [themes, theme]\n", `unknown capability "theme"`},
		{"data-only connection consumer", "capabilities: [themes, visuals]\n" + connections, "data-only themes cannot declare requires.connections"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var loaded, decoded config.PluginMeta
			input := manifest + tc.extra
			require.ErrorContains(t, loaded.Load(strings.NewReader(input)), tc.want)
			require.NoError(t, yaml.Unmarshal([]byte(input), &decoded))
			require.ErrorContains(t, decoded.Validate(), tc.want)
		})
	}

	var mixed config.PluginMeta
	require.NoError(t, mixed.Load(strings.NewReader(manifest+"capabilities: [themes, ui]\n"+connections)))
	require.NoError(t, mixed.Validate())
	require.True(t, mixed.HasUICapabilities())
	require.False(t, mixed.HasBackendCapabilities())
}

func TestThemeManifestReloadDoesNotInheritDeclarations(t *testing.T) {
	const family = "themes: {families: [themes/arctic.theme.json]}\n"
	var meta config.PluginMeta
	require.NoError(t, meta.Load(strings.NewReader(
		"capabilities: [themes]\naccent: {colors: {primary: '#112233'}}\n"+family,
	)))

	require.ErrorContains(t, meta.Load(strings.NewReader("capabilities: [themes]\n")),
		"themes capability requires non-empty themes.families")
	require.ErrorContains(t, meta.Load(strings.NewReader(family)),
		"themes declaration requires the themes capability")

	require.NoError(t, meta.Load(strings.NewReader("accent: {colors: {secondary: '#445566'}}\n")))
	require.Empty(t, meta.Capabilities)
	require.Nil(t, meta.Themes)
	require.Equal(t, "#112233", meta.Accent.Colors.Primary)
	require.Equal(t, "#445566", meta.Accent.Colors.Secondary)
}

func TestThemeManifestRoundTripsAccent(t *testing.T) {
	const accent = "accent: {colors: {primary: '#112233', secondary: '#445566', tertiary: '#778899'}}\n"
	const themes = "themes: {families: [themes/arctic.theme.json]}\n"
	for _, tc := range []struct {
		name, manifest string
		families       []string
		backend, ui    bool
	}{
		{name: "accent only", manifest: accent},
		{name: "data only", manifest: "capabilities: [themes]\n" + themes + accent, families: []string{"themes/arctic.theme.json"}},
		{name: "mixed", manifest: "capabilities: [resource, ui, themes]\n" + themes + accent, families: []string{"themes/arctic.theme.json"}, backend: true, ui: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var loaded config.PluginMeta
			require.NoError(t, loaded.Load(strings.NewReader(tc.manifest)))
			for _, codec := range []struct {
				name      string
				marshal   func(any) ([]byte, error)
				unmarshal func([]byte, any) error
			}{
				{"JSON", json.Marshal, json.Unmarshal},
				{"YAML", yaml.Marshal, yaml.Unmarshal},
			} {
				t.Run(codec.name, func(t *testing.T) {
					wire, err := codec.marshal(loaded)
					require.NoError(t, err)
					var raw map[string]any
					require.NoError(t, codec.unmarshal(wire, &raw))
					require.Equal(t, map[string]any{"colors": map[string]any{
						"primary": "#112233", "secondary": "#445566", "tertiary": "#778899",
					}}, raw["accent"])
					require.NotContains(t, raw, "theme")
					if tc.families == nil {
						require.NotContains(t, raw, "themes")
					} else {
						require.Equal(t, map[string]any{"families": []any{tc.families[0]}}, raw["themes"])
					}
					var decoded config.PluginMeta
					require.NoError(t, codec.unmarshal(wire, &decoded))
					require.NoError(t, decoded.Validate())
					require.Equal(t, tc.backend, decoded.HasBackendCapabilities())
					require.Equal(t, tc.ui, decoded.HasUICapabilities())
				})
			}
		})
	}
}

func TestThemeCapabilityIsDeclarative(t *testing.T) {
	capability, ok := types.ParseCapability("themes")
	require.True(t, ok)
	require.Equal(t, types.CapabilityThemes, capability)
	require.Contains(t, types.AllCapabilities(), capability)
	require.False(t, capability.IsBackend())
	require.True(t, capability.IsData())
	require.True(t, types.CapabilityVisuals.IsData())
	for _, capabilities := range [][]string{{"themes"}, {"visuals"}, {"themes", "visuals"}} {
		require.True(t, types.HasOnlyDataCapabilities(capabilities))
	}
	for _, capabilities := range [][]string{nil, {"themes", "ui"}, {"themes", "resource"}, {"themes", "unknown"}} {
		require.False(t, types.HasOnlyDataCapabilities(capabilities))
	}
}

func TestThemeManifestRejectsRetiredBrandingKey(t *testing.T) {
	const rename = `plugin manifest key "theme" has been renamed to "accent"`
	for _, input := range []string{
		`theme: {colors: {primary: "#112233"}}`,
		"theme: null\n" + `accent: {colors: {primary: "#445566"}}`,
		"branding: &branding {theme: null}\n<<: *branding",
	} {
		var meta config.PluginMeta
		require.ErrorContains(t, meta.Load(strings.NewReader(input)), rename)
		require.ErrorContains(t, yaml.Unmarshal([]byte(input), &meta), rename)
	}
	for _, input := range []string{
		`{"theme":{"colors":{"primary":"#112233"}}}`,
		`{"theme":null,"accent":{"colors":{"primary":"#445566"}}}`,
	} {
		var meta config.PluginMeta
		require.ErrorContains(t, json.Unmarshal([]byte(input), &meta), rename)
	}
}

func TestThemeManifestRoleDeclarations(t *testing.T) {
	const owner = "id: example\ncapabilities: [ui]\n"
	const roles = `roles:
  - id: retrying
    description: Retry progress
    refines: status-progress
    default: {dark: "#33445580"}
  - id: pressure
    derive: data-amber
    default: {light: "#112233"}
`
	var meta config.PluginMeta
	require.NoError(t, meta.Load(strings.NewReader(owner+roles)))
	require.Equal(t, []config.PluginRole{
		{ID: "retrying", Description: "Retry progress", Refines: "status-progress", Default: map[string]string{"dark": "#33445580"}},
		{ID: "pressure", Derive: "data-amber", Default: map[string]string{"light": "#112233"}},
	}, meta.Roles)

	wire, err := json.Marshal(meta)
	require.NoError(t, err)
	var decoded config.PluginMeta
	require.NoError(t, json.Unmarshal(wire, &decoded))
	require.NoError(t, decoded.Validate())
	require.Equal(t, meta.Roles, decoded.Roles)

	for _, tc := range []struct{ name, input, want string }{
		{"invalid namespaced owner", strings.Replace(owner, "example", "example.team", 1) + roles, "lowercase plugin ID"},
		{"invalid role slug", owner + strings.Replace(roles, "retrying", "team.retrying", 1), "invalid plugin role ID"},
		{"duplicate local id", owner + strings.Replace(roles, "id: pressure", "id: retrying", 1), "duplicate plugin role ID"},
		{"no base", owner + strings.Replace(roles, "derive: data-amber", "description: Pressure", 1), "exactly one"},
		{"both bases", owner + strings.Replace(roles, "derive: data-amber", "derive: data-amber\n    refines: status-info", 1), "exactly one"},
		{"refines tint", owner + strings.Replace(roles, "status-progress", "status-progress-tint", 1), "built-in status ink"},
		{"refines ordinary role", owner + strings.Replace(roles, "status-progress", "accent", 1), "built-in status ink"},
		{"derives another plugin role", owner + strings.Replace(roles, "data-amber", "example.retrying", 1), "built-in color role"},
		{"derives a removed alias", owner + strings.Replace(roles, "data-amber", "chart-teal", 1), "built-in color role"},
		{"unknown default scheme", owner + strings.Replace(roles, "default: {dark", "default: {dim", 1), "unknown scheme"},
		{"CSS default", owner + strings.Replace(roles, "#33445580", "var(--ov-accent)", 1), "hex literal"},
		{"palette default", owner + strings.Replace(roles, "#33445580", "{palette.ice}", 1), "hex literal"},
		{"unknown role field", owner + strings.Replace(roles, "description:", "label:", 1), "unknown role field"},
		{"second document", owner + "---\n" + roles, "unexpected second YAML document"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.ErrorContains(t, meta.Load(strings.NewReader(tc.input)), tc.want)
			require.Len(t, meta.Roles, 2, "failed reload must preserve the admitted roles")
		})
	}
	require.NoError(t, meta.Load(strings.NewReader(owner)))
	require.Empty(t, meta.Roles, "omitted roles must not be inherited from an earlier manifest")
}

func TestThemeManifestFamilyPathBounds(t *testing.T) {
	const manifest = "id: example\ncapabilities: [themes]\nthemes:\n  families:\n"
	var paths strings.Builder
	for i := range 16 {
		fmt.Fprintf(&paths, "    - themes/%c.theme.json\n", 'a'+i)
	}
	var meta config.PluginMeta
	require.NoError(t, meta.Load(strings.NewReader(manifest+paths.String())))
	for _, tc := range []struct{ name, files, want string }{
		{"17 files", paths.String() + "    - themes/q.theme.json\n", "1 to 16"},
		{"nested", "    - themes/sub/family.theme.json\n", "invalid theme family path"},
		{"absolute", "    - /themes/family.theme.json\n", "invalid theme family path"},
		{"traversal", "    - themes/../family.theme.json\n", "invalid theme family path"},
		{"wrong suffix", "    - themes/family.json\n", "invalid theme family path"},
		{"duplicate path", "    - themes/a.theme.json\n    - themes/a.theme.json\n", "duplicate theme family path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.ErrorContains(t, meta.Load(strings.NewReader(manifest+tc.files)), tc.want)
		})
	}
}
