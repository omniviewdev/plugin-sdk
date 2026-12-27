package config_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
)

const (
	checkPacks = `checks:
  packs:
    - checks/reliability.yaml
    - policies/core/availability.yaml
`
	checkThemes      = "themes: {families: [themes/arctic.theme.json]}\n"
	checkConnections = `requires:
  connections:
    - plugin: owner
      operations: [get]
      resource_types: [widgets]
`
)

func TestChecksManifestRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name, declarations string
		backend, ui, theme bool
	}{
		{name: "checks only", declarations: "capabilities: [checks]\n"},
		{name: "data packs", declarations: "capabilities: [visuals, checks, themes]\n" + checkThemes, theme: true},
		{name: "with UI", declarations: "capabilities: [ui, checks]\n" + checkConnections, ui: true},
		{name: "with backend", declarations: "capabilities: [resource, themes, checks]\n" + checkThemes + checkConnections,
			backend: true, theme: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var meta config.PluginMeta
			require.NoError(t, meta.Load(strings.NewReader("id: example\n"+tc.declarations+checkPacks)))
			require.NoError(t, meta.Validate())
			require.Equal(t, &config.ChecksSpec{Packs: []string{
				"checks/reliability.yaml", "policies/core/availability.yaml",
			}}, meta.Checks)
			for _, codec := range []struct {
				name      string
				marshal   func(any) ([]byte, error)
				unmarshal func([]byte, any) error
			}{
				{"JSON", json.Marshal, json.Unmarshal},
				{"YAML", yaml.Marshal, yaml.Unmarshal},
			} {
				t.Run(codec.name, func(t *testing.T) {
					wire, err := codec.marshal(meta)
					require.NoError(t, err)
					var raw map[string]any
					require.NoError(t, codec.unmarshal(wire, &raw))
					require.Equal(t, map[string]any{"packs": []any{
						"checks/reliability.yaml", "policies/core/availability.yaml",
					}}, raw["checks"])
					var decoded config.PluginMeta
					require.NoError(t, codec.unmarshal(wire, &decoded))
					require.NoError(t, decoded.Validate())
					require.Equal(t, meta.Checks, decoded.Checks)
					require.Equal(t, tc.backend, decoded.HasBackendCapabilities())
					require.Equal(t, tc.ui, decoded.HasUICapabilities())
					require.Equal(t, !tc.backend && !tc.ui, decoded.IsDataOnly())
					if tc.theme {
						require.Equal(t, &config.ThemesSpec{Families: []string{"themes/arctic.theme.json"}}, decoded.Themes)
					}
				})
			}
		})
	}
}

func TestChecksManifestValidation(t *testing.T) {
	const section = `"checks":{"packs":["checks/core.yaml"]}`
	for _, tc := range []struct{ name, input, want string }{
		{"undeclared", `{` + section + `}`, "checks declaration requires the checks capability"},
		{"other capability", `{"capabilities":["resource"],` + section + `}`, "requires the checks capability"},
		{"undeclared empty section", `{"checks":{}}`, "requires the checks capability"},
		{"missing section", `{"capabilities":["checks"]}`, "requires non-empty checks.packs"},
		{"missing packs", `{"capabilities":["checks"],"checks":{}}`, "requires non-empty checks.packs"},
		{"empty list", `{"capabilities":["checks"],"checks":{"packs":[]}}`, "requires non-empty checks.packs"},
		{"duplicate capability", `{"capabilities":["checks","checks"],` + section + `}`, `duplicate capability "checks"`},
		{"unknown capability", `{"capabilities":["checks","other"],` + section + `}`, `unknown capability "other"`},
		{"missing theme", `{"capabilities":["checks","themes"],` + section + `}`, "requires non-empty themes.families"},
		{"duplicate path", `{"capabilities":["checks"],"checks":{"packs":["a.yaml","b.yaml","a.yaml"]}}`,
			`duplicate check pack path "a.yaml"`},
		{"traversal", `{"capabilities":["checks"],"checks":{"packs":["checks/../core.yaml"]}}`, "invalid check pack path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := `{"id":"acme-widgets",` + strings.TrimPrefix(tc.input, "{")
			var loaded, fromYAML, fromJSON config.PluginMeta
			require.ErrorContains(t, loaded.Load(strings.NewReader(input)), tc.want)
			require.NoError(t, yaml.Unmarshal([]byte(input), &fromYAML))
			require.ErrorContains(t, fromYAML.Validate(), tc.want)
			require.NoError(t, json.Unmarshal([]byte(input), &fromJSON))
			require.ErrorContains(t, fromJSON.Validate(), tc.want)
		})
	}
}

func TestChecksManifestRejectsMalformedDeclarations(t *testing.T) {
	for _, value := range []string{
		`null`, `[]`, `false`, `"checks/core.yaml"`,
		`{"packs":null}`, `{"packs":"checks/core.yaml"}`, `{"packs":{"path":"checks/core.yaml"}}`,
		`{"packs":["checks/core.yaml",null]}`, `{"packs":[1]}`, `{"packs":[true]}`, `{"packs":[{}]}`,
		`{"Packs":["checks/core.yaml"]}`, `{"packs":["checks/core.yaml"],"files":[]}`,
		`{"packs":["checks/core.yaml"],"detectors":[]}`, `{"detectors":null}`, `{"detectors":[{"name":"custom"}]}`,
		`{"packs":["a.yaml"],"packs":["b.yaml"]}`,
	} {
		input := `{"capabilities":["checks"],"checks":` + value + `}`
		var meta config.PluginMeta
		require.Error(t, yaml.Unmarshal([]byte(input), &meta), input)
		require.Error(t, json.Unmarshal([]byte(input), &meta), input)
		require.Error(t, meta.Load(strings.NewReader(input)), input)
	}
	for _, input := range []string{
		"base: &base {checks: null}\n<<: *base",
		"extra: &extra {detectors: []}\nchecks: {packs: [a.yaml], <<: *extra}",
		"list: &list [a.yaml, null]\nchecks: {packs: *list}",
		"capabilities: [checks, null]\n" + checkPacks,
		"capabilities: [checks, true]\n" + checkPacks,
	} {
		var meta config.PluginMeta
		require.Error(t, yaml.Unmarshal([]byte(input), &meta), input)
		require.Error(t, meta.Load(strings.NewReader(input)), input)
	}
	var meta config.PluginMeta
	const repeated = `{"capabilities":["checks"],"checks":{"packs":["a.yaml"]},"checks":{"packs":["b.yaml"]}}`
	require.Error(t, json.Unmarshal([]byte(repeated), &meta))
	require.Error(t, meta.Load(strings.NewReader(repeated)))
}

func TestCheckPackPathBounds(t *testing.T) {
	for _, path := range []string{
		"", " ", ".", "..", "./core.yaml", "../core.yaml", "/core.yaml", "checks/../core.yaml",
		"checks/./core.yaml", "checks//core.yaml", "checks/", `..\core.yaml`, `C:\core.yaml`, "C:/core.yaml",
		`\\server\core.yaml`, "checks/a:b", "checks/a\x00b", "checks/a\nb", "checks/.. /core.yaml", "checks/core.yaml ",
	} {
		require.False(t, config.ValidCheckPackPath(path), path)
		meta := config.PluginMeta{Capabilities: []string{"checks"}, Checks: &config.ChecksSpec{Packs: []string{path}}}
		require.ErrorContains(t, meta.Validate(), "invalid check pack path", path)
	}
	var manifest strings.Builder
	manifest.WriteString("id: acme-widgets\ncapabilities: [checks]\nchecks:\n  packs:\n")
	for i := range config.MaxCheckPacks {
		fmt.Fprintf(&manifest, "    - checks/pack-%d.yaml\n", i)
	}
	var meta config.PluginMeta
	require.NoError(t, meta.Load(strings.NewReader(manifest.String())))
	require.Len(t, meta.Checks.Packs, config.MaxCheckPacks)
	manifest.WriteString("    - extra.yaml\n")
	require.ErrorContains(t, meta.Load(strings.NewReader(manifest.String())), "checks.packs must contain")
	require.Len(t, meta.Checks.Packs, config.MaxCheckPacks)
}

func TestChecksManifestHoldsADataOnlyConnectionConsumer(t *testing.T) {
	for _, declaration := range []string{
		"capabilities: [checks]\n",
		"capabilities: [visuals, checks, themes]\n" + checkThemes,
	} {
		input := "id: acme-widgets\n" + declaration + checkPacks + checkConnections
		var loaded, decoded config.PluginMeta
		require.ErrorContains(t, loaded.Load(strings.NewReader(input)), "need min_ide_version")
		require.NoError(t, yaml.Unmarshal([]byte(input), &decoded))
		require.ErrorContains(t, decoded.Validate(), "need min_ide_version")
	}
}

// A data-only plugin has no process that could change anything: its checks ask to read, of an app that runs them.
func TestDataOnlyChecksRequireToReadOnlyOfANamedRelease(t *testing.T) {
	const release = "min_ide_version: \"0.37.0\"\n"
	load := func(capabilities, version, operations string) error {
		input := "id: acme-widgets\n" + capabilities + version + checkPacks +
			strings.Replace(checkConnections, "[get]", operations, 1)
		var meta config.PluginMeta
		return meta.Load(strings.NewReader(input))
	}
	const checks = "capabilities: [checks]\n"
	require.NoError(t, load(checks, release, "[catalog, get, enumerate]"))
	require.NoError(t, load(checks, "min_ide_version: \"1.0.0\"\n", "[enumerate]"))
	require.ErrorContains(t, load(checks, release, "[enumerate, update]"), "to read only")
	var granted config.PluginMeta
	require.ErrorContains(t, granted.Load(strings.NewReader("id: acme-widgets\n"+checks+release+checkPacks+
		"requires:\n  connections:\n    - plugin: owner\n      grants:\n"+
		"        - {operations: [enumerate], resource_types: [widgets]}\n"+
		"        - {operations: [update], resource_types: [widgets]}\n")), "to read only")
	require.ErrorContains(t, load(checks, "min_ide_version: \"0.36.9\"\n", "[enumerate]"), "need min_ide_version")
}

func TestChecksManifestReload(t *testing.T) {
	const valid = `{"id":"acme-widgets","capabilities":["checks"],"checks":{"packs":["checks/core.yaml"]}}`
	const unrelated = `{"id":"acme-widgets","capabilities":["resource","exec"],"visuals":{"packs":["visuals/core.yaml"]}}`
	for _, codec := range []struct {
		name      string
		marshal   func(any) ([]byte, error)
		unmarshal func([]byte, any) error
	}{
		{"JSON", json.Marshal, json.Unmarshal},
		{"YAML", yaml.Marshal, yaml.Unmarshal},
	} {
		t.Run(codec.name, func(t *testing.T) {
			var meta config.PluginMeta
			require.NoError(t, codec.unmarshal([]byte(valid), &meta))
			require.Error(t, codec.unmarshal([]byte(`{"checks":{"detectors":[]}}`), &meta))
			require.Equal(t, &config.ChecksSpec{Packs: []string{"checks/core.yaml"}}, meta.Checks)
			require.NoError(t, codec.unmarshal([]byte(unrelated), &meta))
			require.NoError(t, meta.Validate())
			require.Nil(t, meta.Checks)
			require.Equal(t, &config.VisualsSpec{Packs: []string{"visuals/core.yaml"}}, meta.Visuals)
			wire, err := codec.marshal(meta)
			require.NoError(t, err)
			var raw map[string]any
			require.NoError(t, codec.unmarshal(wire, &raw))
			require.NotContains(t, raw, "checks")
		})
	}
	var meta config.PluginMeta
	require.NoError(t, meta.Load(strings.NewReader(valid)))
	require.ErrorContains(t, meta.Load(strings.NewReader("id: acme-widgets\ncapabilities: [checks]\n")),
		"requires non-empty checks.packs")
	require.ErrorContains(t, meta.Load(strings.NewReader("id: acme-widgets\n"+checkPacks)),
		"requires the checks capability")
	require.Equal(t, &config.ChecksSpec{Packs: []string{"checks/core.yaml"}}, meta.Checks)
	require.NoError(t, meta.Load(strings.NewReader(unrelated)))
	require.NoError(t, meta.Validate())
	require.Nil(t, meta.Checks)
}

func TestChecksManifestAtomicYAMLReload(t *testing.T) {
	const original = `id: example
capabilities: [resource, checks]
author: {name: First, email: first@example.test}
maintainers: [{name: First}]
tags: [old]
exports: {connections: {operations: [get], resource_types: [widgets]}}
visuals: {packs: [visuals/core.yaml]}
state_isolation: {schema_version: 1, sdk_revision: old}
` + checkConnections + checkPacks
	const changes = `author: {name: Second}
maintainers: [{name: Second}]
tags: [new]
exports: {connections: {operations: [update]}}
requires: {connections: [{plugin: replacement, operations: [get], resource_types: [services]}]}
visuals: {packs: [visuals/new.yaml]}
state_isolation: {sdk_revision: new}
`
	const replacement = changes + "checks: {packs: [checks/new.yaml]}\n"

	defaults := config.PluginMeta{Website: "https://example.test"}
	meta, want := defaults, defaults
	require.NoError(t, meta.Load(strings.NewReader(original)))
	// Decode independently so the expected values cannot alias the reload target.
	require.NoError(t, yaml.Unmarshal([]byte(original), &want))

	require.ErrorContains(t, yaml.Unmarshal([]byte(changes+"checks: {packs: [false]}\n"), &meta),
		"checks.packs must be a list of paths")
	require.Equal(t, want, meta)
	require.ErrorContains(t, meta.Load(strings.NewReader("id: example\n"+replacement+"capabilities: [checks]\n")),
		"data-only checks that require connections need min_ide_version")
	require.Equal(t, want, meta)

	require.NoError(t, meta.Load(strings.NewReader("id: example\ncapabilities: [resource]\n")))
	want.Capabilities = []string{"resource"}
	want.Checks = nil
	require.Equal(t, want, meta)

	require.NoError(t, meta.Load(strings.NewReader("id: example\n"+replacement+"capabilities: [resource, checks]\n")))
	require.Equal(t, &config.PluginAuthor{Name: "Second", Email: "first@example.test"}, meta.Author)
	require.Equal(t, &config.ConnectionExport{
		Operations: []string{"update"}, ResourceTypes: []string{"widgets"},
	}, meta.Exports.Connections)
	require.Equal(t, []config.ConnectionRequirement{{
		Plugin: "replacement", Operations: []string{"get"}, ResourceTypes: []string{"services"},
	}}, meta.Requires.Connections)
	require.Equal(t, &config.StateIsolationProvenance{SchemaVersion: 1, SDKRevision: "new"}, meta.StateIsolation)
	require.Equal(t, []string{"checks/new.yaml"}, meta.Checks.Packs)
}
