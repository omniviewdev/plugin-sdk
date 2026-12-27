package config_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/internal/manifestschema"
	"github.com/omniviewdev/plugin-sdk/pkg/config"
)

const strictBase = "id: acme-widgets\ncapabilities: [resource]\n"

func TestLoadRefusesUnknownKeyWithPathAndLine(t *testing.T) {
	for _, tc := range []struct {
		name, manifest, want string
	}{
		{
			"top level", strictBase + "gadget: {}\n",
			`plugin.yaml: line 3: unknown key "gadget" (at gadget)`,
		},
		{
			"typo of a known key", "id: acme-widgets\ncapabilites: [resource]\n",
			`plugin.yaml: line 2: unknown key "capabilites" (at capabilites)`,
		},
		{
			"nested", strictBase + "requires:\n  foo: 1\n",
			`plugin.yaml: line 4: unknown key "foo" (at requires.foo)`,
		},
		{
			"under a list item",
			strictBase + "maintainers:\n  - name: Ada\n    email: a@acme.test\n    phone: 1\n",
			`plugin.yaml: line 6: unknown key "phone" (at maintainers[0].phone)`,
		},
		{
			"second list item", strictBase + "maintainers:\n  - name: Ada\n  - name: Bo\n    fax: 1\n",
			`plugin.yaml: line 6: unknown key "fax" (at maintainers[1].fax)`,
		},
		{
			"two levels",
			strictBase + "requires:\n  connections:\n    - plugin: acme-gadgets\n      type: gcp\n",
			`plugin.yaml: line 6: unknown key "type" (at requires.connections[0].type)`,
		},
		{
			"pointer struct", strictBase + "author:\n  name: Ada\n  nick: ada\n",
			`plugin.yaml: line 5: unknown key "nick" (at author.nick)`,
		},
		{
			"escaped key", "author:\n  \"a\\n\\t\\x1b\\u202e\\\"\\\\\": hunter2\n",
			`plugin.yaml: line 2: unknown key "a\x0a\x09\x1b\xe2\x80\xae\x22\x5c" (at author.a\x0a\x09\x1b\xe2\x80\xae\x22\x5c)`,
		},
		{
			"bounded key", "author:\n  " + strings.Repeat("a", 200) + ": hunter2\n",
			`plugin.yaml: line 2: unknown key "` + strings.Repeat("a", 64) + `…" (at author.` + strings.Repeat("a", 64) + `…)`,
		},
		{
			"inside an accent", strictBase + "accent:\n  colors:\n    primary: red\n    shade: blue\n",
			`plugin.yaml: line 6: unknown key "shade" (at accent.colors.shade)`,
		},
		{
			"inside the isolation block", strictBase + "state_isolation:\n  capability: x\n  trust: 1\n",
			`plugin.yaml: line 5: unknown key "trust" (at state_isolation.trust)`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var meta config.PluginMeta
			err := meta.Load(strings.NewReader(tc.manifest))
			require.EqualError(t, err, tc.want)
			require.ErrorIs(t, err, manifestschema.ErrUnknownKey)
			require.Zero(t, meta, "a refused manifest leaves the value alone")
		})
	}
}

// A type error below a live key is redacted to its line: the retired keys no
// longer reach typed decoding, so this is the case that keeps that check.
func TestLoadRedactsATypeErrorOfTheIsolationSchemaVersion(t *testing.T) {
	var meta config.PluginMeta
	err := meta.Load(strings.NewReader(strictBase + "state_isolation: {schema_version: hunter2}\n"))
	require.EqualError(t, err, "plugin.yaml: line 3: cannot unmarshal field (at $)")
	require.Zero(t, meta)
}

func TestLoadNeverQuotesAValue(t *testing.T) {
	var meta config.PluginMeta
	for _, manifest := range []string{
		strictBase + "description: hunter2\nwidget: hunter2\n",
		"schema_version: hunter2",
		"dependencies: [hunter2]",
		"state_isolation: {schema_version: hunter2}",
		"author: *hunter2",
		"roles: [{default: {dark: hunter2, dark: hunter2}}]",
	} {
		err := meta.Load(strings.NewReader(manifest))
		require.Error(t, err)
		require.NotContains(t, err.Error(), "hunter2")
	}
}

// Each retired key has its own sentence, the line of the key and its path, and
// no value. The refusal comes before an unknown key later in the document.
func TestLoadRefusesEachRetiredKeyWithItsSentence(t *testing.T) {
	for _, tc := range []struct{ key, value, sentence string }{
		{"theme", "\n  colors: {}", `plugin manifest key "theme" has been renamed to "accent"`},
		{"schema_version", " 1", `plugin manifest key "schema_version" was removed; delete it`},
		{
			"sdk_protocol_version", " 3",
			`plugin manifest key "sdk_protocol_version" was removed; the SDK sends the protocol it was built with`,
		},
		{
			"dependencies", " [acme-gadgets]",
			`plugin manifest key "dependencies" was removed; declare a connection dependency under requires.connections`,
		},
		{
			"components", "\n  resource: [{name: panel}]",
			`plugin manifest key "components" was removed; contributions are declared by the plugin's UI build`,
		},
	} {
		t.Run(tc.key, func(t *testing.T) {
			var meta config.PluginMeta
			err := meta.Load(strings.NewReader(strictBase + tc.key + ":" + tc.value + "\ngadget: {}\n"))
			require.EqualError(t, err, fmt.Sprintf("plugin.yaml: line 3: %s (at %s)", tc.sentence, tc.key))
			require.Zero(t, meta)
			var direct config.PluginMeta
			err = yaml.Unmarshal([]byte(strictBase+tc.key+":"+tc.value+"\n"), &direct)
			require.ErrorContains(t, err, tc.sentence)
		})
	}
}

// SDK v0.58.0 and earlier wrote dependencies and components with an empty
// value on every serialisation, so dev links, workspace archives and exported
// theme bundles on disk carry them. The loader reads and ignores exactly that
// empty form. It wrote schema_version and sdk_protocol_version only when set
// (omitempty), so those two have nothing to tolerate.
func TestLoadIgnoresTheEmptyFormOlderToolsWrote(t *testing.T) {
	for _, tc := range []struct{ name, manifest string }{
		{"dependencies, empty list", "dependencies: []\n"},
		{"dependencies, null", "dependencies: null\n"},
		{"dependencies, no value", "dependencies:\n"},
		{"dependencies, tilde", "dependencies: ~\n"},
		{"components, block form as written", "components:\n    resource: []\n"},
		{"components, flow form", "components: {resource: []}\n"},
		{"components, resource null", "components: {resource: null}\n"},
		{"components, empty mapping", "components: {}\n"},
		{"components, null", "components: null\n"},
		{"components, no value", "components:\n"},
		{"both, as the old serialiser wrote them", "dependencies: []\ncomponents:\n    resource: []\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var meta config.PluginMeta
			require.NoError(t, meta.Load(strings.NewReader(strictBase+tc.manifest)))
			require.Equal(t, "acme-widgets", meta.ID)
			var direct config.PluginMeta
			require.NoError(t, yaml.Unmarshal([]byte(strictBase+tc.manifest), &direct))
			require.Equal(t, meta, direct)
		})
	}
}

// Only the empty form is read. A value, another shape, a tag, an anchor or a
// duplicate fails, and a value fails with the key's sentence.
func TestLoadRefusesWhatIsNotTheEmptyFormOlderToolsWrote(t *testing.T) {
	for _, tc := range []struct{ name, manifest, want string }{
		{"dependencies, one item", "dependencies: [acme-gadgets]\n", "dependencies"},
		{"dependencies, empty string", "dependencies: \"\"\n", "dependencies"},
		{"dependencies, a mapping", "dependencies: {}\n", "dependencies"},
		{"dependencies, a scalar", "dependencies: 1\n", "dependencies"},
		{"dependencies, an empty list with a tag", "dependencies: !!seq []\n", "dependencies"},
		{"dependencies, an anchored list", "dependencies: &a []\n", "dependencies"},
		{"components, one component", "components: {resource: [{name: panel}]}\n", "components"},
		{"components, another key", "components: {resource: [], extra: 1}\n", "components"},
		{"components, another key only", "components: {extra: []}\n", "components"},
		{"components, a list", "components: []\n", "components"},
		{"components, a scalar", "components: 1\n", "components"},
		{"components, a quoted key that is not resource", "components: {\"Resource\": []}\n", "components"},
		{"components, resource is a string", "components: {resource: \"\"}\n", "components"},
		{"schema_version, zero", "schema_version: 0\n", "schema_version"},
		{"schema_version, empty", "schema_version:\n", "schema_version"},
		{"sdk_protocol_version, zero", "sdk_protocol_version: 0\n", "sdk_protocol_version"},
		{"sdk_protocol_version, null", "sdk_protocol_version: null\n", "sdk_protocol_version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var meta config.PluginMeta
			err := meta.Load(strings.NewReader(strictBase + tc.manifest))
			require.Error(t, err)
			sentence, retired := config.RetiredKey(tc.want)
			require.True(t, retired)
			require.EqualError(t, err, fmt.Sprintf("plugin.yaml: line 3: %s (at %s)", sentence, tc.want))
			require.Zero(t, meta)
		})
	}

	var meta config.PluginMeta
	err := meta.Load(strings.NewReader(strictBase + "dependencies: []\ndependencies: []\n"))
	require.EqualError(t, err, "plugin.yaml: line 4: duplicate key (at dependencies)")
}

// The bytes SDK v0.58.0 wrote, committed in the accept corpus, still load.
func TestLoadReadsWhatSDKv058Wrote(t *testing.T) {
	paths, err := filepath.Glob("../../schema/plugin/testdata/accept/v0.58.0-*.yaml")
	require.NoError(t, err)
	require.Len(t, paths, 2)
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			manifest, readErr := os.ReadFile(path)
			require.NoError(t, readErr)
			var meta config.PluginMeta
			require.NoError(t, meta.Load(bytes.NewReader(manifest)))
		})
	}
}

// What this SDK writes holds no retired key, so a tool that reads a manifest
// back and writes it again carries none forward.
func TestSerialiserWritesNoRetiredKey(t *testing.T) {
	for name, meta := range map[string]config.PluginMeta{"zero": {}, "populated": populatedManifest()} {
		t.Run(name, func(t *testing.T) {
			encoded, err := yaml.Marshal(meta)
			require.NoError(t, err)
			var asYAML map[string]any
			require.NoError(t, yaml.Unmarshal(encoded, &asYAML))
			wire, err := json.Marshal(meta)
			require.NoError(t, err)
			var asJSON map[string]any
			require.NoError(t, json.Unmarshal(wire, &asJSON))
			for _, key := range []string{"theme", "schema_version", "sdk_protocol_version", "dependencies", "components"} {
				require.NotContains(t, asYAML, key)
				require.NotContains(t, asJSON, key)
			}
		})
	}
}

func TestRetiredKeyAnswersTheFiveKeysAndNothingElse(t *testing.T) {
	for _, key := range []string{"theme", "schema_version", "sdk_protocol_version", "dependencies", "components"} {
		sentence, ok := config.RetiredKey(key)
		require.True(t, ok, key)
		require.Contains(t, sentence, `"`+key+`"`)
	}
	for _, key := range []string{"", "accent", "requires", "state_isolation", "min_ide_version", "Theme", "gadget"} {
		sentence, ok := config.RetiredKey(key)
		require.False(t, ok, key)
		require.Empty(t, sentence)
	}
}

// A key of the same name below another key is not the retired top-level key:
// state_isolation.schema_version is live.
func TestLoadKeepsTheIsolationSchemaVersion(t *testing.T) {
	var meta config.PluginMeta
	require.NoError(t, meta.Load(strings.NewReader(strictBase+"state_isolation: {schema_version: 1}\n")))
	require.Equal(t, 1, meta.StateIsolation.SchemaVersion)
	err := meta.Load(strings.NewReader(strictBase + "requires: {dependencies: []}\n"))
	require.EqualError(t, err, `plugin.yaml: line 3: unknown key "dependencies" (at requires.dependencies)`)
}

func TestLoadRefusesUnknownKeyOfASelfDecodingType(t *testing.T) {
	for _, tc := range []struct {
		path, manifest string
		line           int
	}{
		{"checks", "checks:\n  packs: [a.yaml]\n  extra: 1", 3},
		{"themes", "themes:\n  families: [a.json]\n  extra: 1", 3},
		{"roles[0]", "roles:\n  - id: a\n    derive: border-control\n    extra: 1", 4},
		{"telemetry", "telemetry:\n  extra: 1", 2},
		{"telemetry.ui", "telemetry:\n  ui:\n    extra: []", 3},
		{"telemetry.ui.spans[0]", "telemetry:\n  ui:\n    spans: [{name: a, extra: 1}]", 3},
		{"telemetry.ui.events[0]", "telemetry:\n  ui:\n    events: [{name: a, extra: 1}]", 3},
		{"telemetry.ui.metrics[0]", "telemetry:\n  ui:\n    metrics: [{name: a, instrument: counter, extra: 1}]", 3},
		{"telemetry.ui.events[0].attributes[0]",
			"telemetry:\n  ui:\n    events: [{name: a, attributes: [{key: plugin.a, type: bool, extra: 1}]}]", 3},
	} {
		t.Run(tc.path, func(t *testing.T) {
			var meta config.PluginMeta
			err := meta.Load(strings.NewReader(tc.manifest))
			require.EqualError(t, err, fmt.Sprintf(`plugin.yaml: line %d: unknown key "extra" (at %s.extra)`, tc.line, tc.path))
			require.ErrorIs(t, err, manifestschema.ErrUnknownKey)
			if strings.HasPrefix(tc.path, "telemetry") {
				require.ErrorIs(t, err, config.ErrInvalidTelemetry)
			} else {
				require.NotErrorIs(t, err, config.ErrInvalidTelemetry)
			}
		})
	}
}

func TestEveryKeyHasAYAMLTag(t *testing.T) {
	// A field with no yaml tag would take the lower-cased Go name as its key.
	for _, typ := range config.ManifestKeys().Structs() {
		for i := range typ.NumField() {
			sf := typ.Field(i)
			if sf.IsExported() {
				require.NotEmpty(t, sf.Tag.Get("yaml"), "%s.%s has no yaml tag", typ, sf.Name)
			}
		}
	}
}

func populatedManifest() config.PluginMeta {
	minimum, maximum := int64(0), int64(9)
	return config.PluginMeta{
		MinIDEVersion: "0.37.0",
		ID:            "acme-widgets",
		Version:       "1.2.3",
		Name:          "Widgets",
		Icon:          "widgets",
		IconURL:       "https://acme.test/icon.png",
		Description:   "Widgets for gadgets.",
		Repository:    "https://acme.test/widgets",
		Website:       "https://acme.test",
		Category:      "tools",
		License:       "Apache-2.0",
		Author:        &config.PluginAuthor{Name: "Ada", Email: "ada@acme.test", URL: "https://acme.test/ada"},
		Maintainers:   []config.PluginMaintainer{{Name: "Bo", Email: "bo@acme.test"}},
		Tags:          []string{"widgets"},
		Capabilities:  []string{"resource", "ui", "themes", "visuals", "checks", "agent", "views"},
		Accent: config.PluginTheme{Colors: config.PluginThemeColors{
			Primary: "#111111", Secondary: "#222222", Tertiary: "#333333",
		}},
		Exports: &config.ExportsSpec{Connections: &config.ConnectionExport{
			Operations: []string{"get"}, ResourceTypes: []string{"widgets/*"},
			Grants:  []config.RequirementGrant{{Operations: []string{"catalog"}, ResourceTypes: []string{"parts/*"}}},
			Actions: []string{"restart"},
		}},
		Requires: &config.RequiresSpec{Connections: []config.ConnectionRequirement{{
			Plugin: "acme-gadgets", Operations: []string{"get"}, ResourceTypes: []string{"gadgets/*"}, Optional: true,
		}, {
			Plugin: "acme-gears",
			Grants: []config.RequirementGrant{{Operations: []string{"get"}, ResourceTypes: []string{"gears"}}},
		}}},
		Visuals: &config.VisualsSpec{Packs: []string{"visuals/core.yaml"}},
		Checks:  &config.ChecksSpec{Packs: []string{"checks/core.yaml"}},
		Views:   &config.ViewsSpec{Files: []string{"views/widget.yaml"}},
		Themes:  &config.ThemesSpec{Families: []string{"themes/acme.theme.json"}},
		Agent: &config.AgentSpec{
			Instructions: "agent/instructions.md",
			Prompts:      []string{"agent/prompts/explain.prompt.md"},
			Skills:       []string{"agent/skills/crashloop"},
		},
		Roles: []config.PluginRole{
			{
				ID: "retrying", Description: "A retry runs.", Refines: "status-progress",
				Default: map[string]string{"dark": "#81A1C1"},
			},
			{ID: "outline", Derive: "border-control"},
		},
		StateIsolation: &config.StateIsolationProvenance{
			SchemaVersion: 1, Capability: "state-isolation", SDKModule: config.StateIsolationSDKModule,
			SDKRevision: "abc", SDKSourceSHA256: "def", BinarySHA256: "012",
		},
		Telemetry: &config.TelemetrySpec{
			Registry: "telemetry/registry.yaml",
			UI: &config.UITelemetrySpec{
				Spans: []config.UISpanSpec{{Name: "widgets.open", Attributes: []config.UIAttributeSpec{
					{Key: "plugin.kind", Type: config.UIAttributeEnum, Values: []string{"a", "b"}},
				}}},
				Metrics: []config.UIMetricSpec{{
					Name: "widgets.count", Instrument: config.UIInstrumentHistogram, Unit: "1", Bounds: []float64{1, 5},
					Attributes: []config.UIAttributeSpec{
						{Key: "plugin.size", Type: config.UIAttributeInt, Min: &minimum, Max: &maximum},
					},
				}},
				Events: []config.UIEventSpec{{Name: "widgets.shown", Attributes: []config.UIAttributeSpec{
					{Key: "plugin.ok", Type: config.UIAttributeBool},
				}}},
			},
		},
	}
}

// covered marks every (struct, field) pair that holds a non-zero value.
func covered(value reflect.Value, seen map[string]bool) {
	switch value.Kind() { //nolint:exhaustive // only containers and structs hold keys
	case reflect.Pointer:
		if !value.IsNil() {
			covered(value.Elem(), seen)
		}
	case reflect.Slice:
		for i := range value.Len() {
			covered(value.Index(i), seen)
		}
	case reflect.Struct:
		for i := range value.NumField() {
			sf := value.Type().Field(i)
			if sf.IsExported() && !value.Field(i).IsZero() {
				seen[value.Type().String()+"."+sf.Name] = true
				covered(value.Field(i), seen)
			}
		}
	default:
	}
}

func TestManifestRoundTripsThroughYAML(t *testing.T) {
	want := populatedManifest()

	seen := map[string]bool{}
	covered(reflect.ValueOf(want), seen)
	for _, typ := range config.ManifestKeys().Structs() {
		for i := range typ.NumField() {
			if sf := typ.Field(i); sf.IsExported() {
				require.True(t, seen[typ.String()+"."+sf.Name], "populatedManifest leaves %s.%s empty", typ, sf.Name)
			}
		}
	}

	written, err := yaml.Marshal(want)
	require.NoError(t, err)
	var got config.PluginMeta
	require.NoError(t, got.Load(strings.NewReader(string(written))), string(written))
	require.Equal(t, want, got)
}

func TestLoadRejectsUnsupportedYAMLBeforeDecoding(t *testing.T) {
	for _, tc := range []struct {
		name, manifest, want string
	}{
		{"tagged root", "!!null {unknown: hunter2}", "line 1: unsupported YAML tag (at $)"},
		{"nested tag", "author:\n  !!null {unknown: hunter2}", "line 2: unsupported YAML tag (at author)"},
		{"binary key", "!!binary aWQ=: hunter2", "line 1: unsupported YAML tag (at $)"},
		{"binary value", "name: !!binary YQ==", "line 1: unsupported YAML tag (at name)"},
		{"custom tag", "tags: [!secret hunter2]", "line 1: unsupported YAML tag (at tags[0])"},
		{"wrong scalar tag", "version: !!int hunter2", "line 1: unsupported YAML tag (at version)"},
		{"merge tag value", "name: !!merge hunter2", "line 1: unsupported YAML tag (at name)"},
		{"anchor", "author: &private {name: hunter2}", "line 1: YAML anchors are not allowed (at author)"},
		{"alias key source", "id: &private hunter2\n*private : no", "line 1: YAML anchors are not allowed (at id)"},
		{"merge", "id: example\n<<: {name: hunter2}", "line 2: YAML merge keys are not allowed (at $)"},
		{"quoted merge", "author: {'<<': {name: Ada}}", "line 1: YAML merge keys are not allowed (at author)"},
		{"merge tag key", "!!merge id: hunter2", "line 1: YAML merge keys are not allowed (at $)"},
		{"recursive merge", "author:\n  <<: &a [*a, *a]", "line 2: YAML merge keys are not allowed (at author)"},
		{"sequence key", "? [hunter2]\n: x\n<<: {}", "line 1: mapping keys must be strings (at $)"},
		{"mapping key", "author:\n  ? {name: hunter2}\n  : x", "line 2: mapping keys must be strings (at author)"},
		{"number key", "42: hunter2", "line 1: mapping keys must be strings (at $)"},
		{"boolean key", "author: {true: x}", "line 1: mapping keys must be strings (at author)"},
		{"null key", "null: x", "line 1: mapping keys must be strings (at $)"},
		{"duplicate", "id: x\n'id': hunter2", "line 2: duplicate key (at id)"},
		{"duplicate in map", "roles: [{default: {dark: x, dark: y}}]", "line 1: duplicate key (at roles[0].default.dark)"},
		{"hostile map path", `roles: [{default: {"a\nb": [!secret x]}}]`,
			`line 1: unsupported YAML tag (at roles[0].default.a\x0ab[0])`},
		{"wrong shape", "id: [x, &private hunter2]", "line 1: YAML anchors are not allowed (at id[1])"},
		{"second document", "id: x\n---\nid: hunter2", "line 2: unexpected second YAML document (at $)"},
		{"sequence root", "[hunter2]", "line 1: plugin manifest must be a mapping (at $)"},
		{"scalar root", "hunter2", "line 1: plugin manifest must be a mapping (at $)"},
		{"null root", "null", "line 1: plugin manifest must be a mapping (at $)"},
		{"empty stream", "", "line 1: plugin manifest must be a mapping (at $)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			meta := config.PluginMeta{ID: "original"}
			err := meta.Load(strings.NewReader(tc.manifest))
			require.EqualError(t, err, "plugin.yaml: "+tc.want)
			require.Equal(t, config.PluginMeta{ID: "original"}, meta)
		})
	}
}

func TestLoadAcceptsMatchingCoreTags(t *testing.T) {
	var meta config.PluginMeta
	const manifest = "!!map {id: !!str widgets, state_isolation: !!map {schema_version: !!int 2}, tags: !!seq [ok]}"
	require.NoError(t, meta.Load(strings.NewReader(manifest)))
	require.Equal(t, "widgets", meta.ID)
	require.Equal(t, 2, meta.StateIsolation.SchemaVersion)
	require.Equal(t, []string{"ok"}, meta.Tags)
}

func TestLoadBoundsYAML(t *testing.T) {
	var meta config.PluginMeta
	// Root, key and sequence use three nodes. The first excess item has index 65533.
	err := meta.Load(strings.NewReader("tags: [" + strings.Repeat("x,", 65534) + "]"))
	require.ErrorIs(t, err, manifestschema.ErrTooComplex)
	require.EqualError(t, err, "plugin.yaml: line 1: document is too complex: node limit exceeded (at tags[65533])")

	err = meta.Load(strings.NewReader("tags: " + strings.Repeat("[", 32) + strings.Repeat("]", 32)))
	require.ErrorIs(t, err, manifestschema.ErrTooComplex)
	require.EqualError(t, err, "plugin.yaml: line 1: document is too complex: depth limit exceeded (at tags"+
		strings.Repeat("[0]", 31)+")")

	var wide strings.Builder
	wide.WriteString("roles:\n  - default:\n")
	for i := range 129 {
		fmt.Fprintf(&wide, "      key%d: red\n", i)
	}
	err = meta.Load(strings.NewReader(wide.String()))
	require.ErrorIs(t, err, manifestschema.ErrTooComplex)
	require.EqualError(t, err,
		"plugin.yaml: line 3: document is too complex: mapping limit exceeded (at roles[0].default)")
}
