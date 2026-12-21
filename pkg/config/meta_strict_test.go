package config_test

import (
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
			"top level", strictBase + "agent: {}\n",
			`plugin.yaml: line 3: unknown key "agent" (at agent)`,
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
			"through a top-level merge key", "id: acme-widgets\n<<: {agent: 1}\n",
			`plugin.yaml: line 2: unknown key "agent" (at agent)`,
		},
		{
			"merged mapping", strictBase + "author:\n  <<: &extra\n    nick: ada\n  name: Ada\n",
			`plugin.yaml: line 5: unknown key "nick" (at author.nick)`,
		},
		{
			"merged sequence", strictBase + "author:\n  <<: [{nick: ada}]\n",
			`plugin.yaml: line 4: unknown key "nick" (at author.nick)`,
		},
		{
			"through an alias",
			strictBase + "maintainers:\n  - &m {name: Ada, email: a@acme.test, phone: 1}\n  - *m\n",
			`plugin.yaml: line 4: unknown key "phone" (at maintainers[0].phone)`,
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

func TestLoadNeverQuotesAValue(t *testing.T) {
	var meta config.PluginMeta
	err := meta.Load(strings.NewReader(strictBase + "description: hunter2\nwidget: hunter2\n"))
	require.Error(t, err)
	require.NotContains(t, err.Error(), "hunter2")
}

func TestLoadKeepsNamedRetiredThemeSentence(t *testing.T) {
	var meta config.PluginMeta
	err := meta.Load(strings.NewReader(strictBase + "theme:\n  colors: {}\nagent: {}\n"))
	require.EqualError(t, err, config.RetiredThemeBranding)
}

func TestLoadRefusesUnknownKeyOfASelfDecodingType(t *testing.T) {
	const header = "id: acme-widgets\ncapabilities: [ui]\n"
	// The walk trusts these types; each must refuse an unknown key itself.
	for name, manifest := range map[string]string{
		"checks":           "id: acme-widgets\ncapabilities: [checks]\nchecks:\n  packs: [a.yaml]\n  extra: 1\n",
		"roles":            header + "roles:\n  - id: a\n    derive: border-control\n    extra: 1\n",
		"telemetry":        header + "telemetry:\n  extra: 1\n",
		"telemetry.ui":     header + "telemetry:\n  ui:\n    extra: []\n",
		"telemetry.span":   header + "telemetry:\n  ui:\n    spans: [{name: a, extra: 1}]\n",
		"telemetry.event":  header + "telemetry:\n  ui:\n    events: [{name: a, extra: 1}]\n",
		"telemetry.metric": header + "telemetry:\n  ui:\n    metrics: [{name: a, instrument: counter, extra: 1}]\n",
		"telemetry.attr": header +
			"telemetry:\n  ui:\n    events: [{name: a, attributes: [{key: plugin.a, type: bool, extra: 1}]}]\n",
	} {
		t.Run(name, func(t *testing.T) {
			var meta config.PluginMeta
			require.ErrorContains(t, meta.Load(strings.NewReader(manifest)), "extra")
		})
	}
	t.Run("themes", func(t *testing.T) {
		var meta config.PluginMeta
		manifest := "id: acme-widgets\ncapabilities: [themes]\nthemes:\n  families: [a.json]\n  extra: 1\n"
		require.ErrorContains(t, meta.Load(strings.NewReader(manifest)), "only a families list")
	})
}

// TestEverySelfDecodingTypeIsListed fails for a new manifest type with its own
// UnmarshalYAML until it is listed here, which is the moment to check that the
// type refuses an unknown key.
func TestEverySelfDecodingTypeIsListed(t *testing.T) {
	listed := map[reflect.Type]bool{
		reflect.TypeFor[config.ChecksSpec]():      true,
		reflect.TypeFor[config.ThemesSpec]():      true,
		reflect.TypeFor[config.PluginRole]():      true,
		reflect.TypeFor[config.TelemetrySpec]():   true,
		reflect.TypeFor[config.UITelemetrySpec](): true,
		reflect.TypeFor[config.UISpanSpec]():      true,
		reflect.TypeFor[config.UIEventSpec]():     true,
		reflect.TypeFor[config.UIMetricSpec]():    true,
		reflect.TypeFor[config.UIAttributeSpec](): true,
		reflect.TypeFor[config.PluginMeta]():      true, // the root, walked first
	}
	seen := map[reflect.Type]bool{}
	for _, typ := range config.ManifestKeys().Structs() {
		seen[typ] = true
		if manifestschema.Trusted(typ) {
			require.True(t, listed[typ], "%s decodes itself: check it refuses unknown keys, then list it", typ)
		}
	}
	for typ := range listed {
		require.True(t, seen[typ], "%s is listed but no longer part of the manifest", typ)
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
		ID:           "acme-widgets",
		Version:      "1.2.3",
		Name:         "Widgets",
		Icon:         "widgets",
		IconURL:      "https://acme.test/icon.png",
		Description:  "Widgets for gadgets.",
		Repository:   "https://acme.test/widgets",
		Website:      "https://acme.test",
		Category:     "tools",
		License:      "Apache-2.0",
		Author:       &config.PluginAuthor{Name: "Ada", Email: "ada@acme.test", URL: "https://acme.test/ada"},
		Maintainers:  []config.PluginMaintainer{{Name: "Bo", Email: "bo@acme.test"}},
		Tags:         []string{"widgets"},
		Dependencies: []string{"acme-gadgets"},
		Capabilities: []string{"resource", "ui", "themes", "visuals", "checks"},
		Accent: config.PluginTheme{Colors: config.PluginThemeColors{
			Primary: "#111111", Secondary: "#222222", Tertiary: "#333333",
		}},
		Components: config.PluginComponents{Resource: []config.PluginResourceComponent{{
			Name: "panel", Plugin: "acme-widgets", Area: config.PluginComponentAreaSidebar,
			Resources: []string{"widgets::v1::Widget"}, ExtensionPoint: "Panel",
		}}},
		SchemaVersion:      2,
		SDKProtocolVersion: 3,
		Exports: &config.ExportsSpec{Connections: &config.ConnectionExport{
			Operations: []string{"get"}, ResourceTypes: []string{"widgets/*"},
		}},
		Requires: &config.RequiresSpec{Connections: []config.ConnectionRequirement{{
			Plugin: "acme-gadgets", Operations: []string{"get"}, ResourceTypes: []string{"gadgets/*"},
		}}},
		Visuals: &config.VisualsSpec{Packs: []string{"visuals/core.yaml"}},
		Checks:  &config.ChecksSpec{Packs: []string{"checks/core.yaml"}},
		Themes:  &config.ThemesSpec{Families: []string{"themes/acme.theme.json"}},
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

func TestMergeKeyKnownKeysStillLoad(t *testing.T) {
	var meta config.PluginMeta
	manifest := strictBase + "author: &a\n  name: Ada\nmaintainers:\n  - <<: *a\n    email: a@acme.test\n"
	require.NoError(t, meta.Load(strings.NewReader(manifest)))
	require.Equal(t, "Ada", meta.Maintainers[0].Name)
}

func TestWalkBoundsAliasExpansion(t *testing.T) {
	// An alias is walked at every use. The walk stops at its budget instead of
	// expanding a document no manifest needs.
	var doc strings.Builder
	doc.WriteString(strictBase + "maintainers:\n  - &m {name: Ada, email: a@acme.test}\n")
	for range 40000 {
		doc.WriteString("  - *m\n")
	}
	var meta config.PluginMeta
	require.ErrorIs(t, meta.Load(strings.NewReader(doc.String())), manifestschema.ErrTooComplex)
}
