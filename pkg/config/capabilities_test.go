package config_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
)

func TestIsDataOnly(t *testing.T) {
	for _, tc := range []struct {
		capabilities []string
		want         bool
	}{
		{nil, false},
		{[]string{}, false},
		{[]string{"themes"}, true},
		{[]string{"visuals"}, true},
		{[]string{"checks"}, true},
		{[]string{"agent"}, true},
		{[]string{"agent", "ui"}, false},
		{[]string{"agent", "resource"}, false},
		{[]string{"agent", "themes", "visuals", "checks"}, true},
		{[]string{"themes", "visuals", "checks"}, true},
		{[]string{"themes", "ui"}, false},
		{[]string{"resource"}, false},
		{[]string{"resource", "checks"}, false},
		{[]string{"themes", "bogus"}, false},
	} {
		meta := config.PluginMeta{Capabilities: tc.capabilities}
		require.Equal(t, tc.want, meta.IsDataOnly(), "%q", tc.capabilities)
	}
}

func TestDeclaresThemes(t *testing.T) {
	require.True(t, config.PluginMeta{Capabilities: []string{"visuals", "themes"}}.DeclaresThemes())
	require.False(t, config.PluginMeta{Capabilities: []string{"visuals", "checks"}}.DeclaresThemes())
	require.False(t, config.PluginMeta{}.DeclaresThemes())
}

func TestManifestAndListAgreeOnKinds(t *testing.T) {
	for _, name := range capability.Names() {
		c := capability.Capability(name)
		meta := config.PluginMeta{Capabilities: []string{name}}
		require.Equal(t, c.IsBackend(), meta.HasBackendCapabilities(), name)
		require.Equal(t, c == capability.UI, meta.HasUICapabilities(), name)
		require.Equal(t, c.IsData(), meta.IsDataOnly(), name)
	}
	meta := config.PluginMeta{Capabilities: []string{"credential-future", "ui"}}
	require.False(t, meta.HasBackendCapabilities(), "an unknown name must not select a backend process")
}

func TestLoadRefusesABadCapabilityList(t *testing.T) {
	for name, tc := range map[string]struct{ manifest, want string }{
		"unknown":          {"id: acme\ncapabilities: [resource, bogus]\n", `unknown capability "bogus"`},
		"unknown only":     {"id: acme\ncapabilities: [bogus]\n", `unknown capability "bogus"`},
		"tools lane":       {"id: acme\ncapabilities: [resource, tools]\n", `unknown capability "tools"`},
		"tools alone":      {"id: acme\ncapabilities: [tools]\n", `unknown capability "tools"`},
		"capital":          {"id: acme\ncapabilities: [Resource]\n", `unknown capability "Resource"`},
		"repeated":         {"id: acme\ncapabilities: [ui, resource, ui]\n", `duplicate capability "ui"`},
		"repeated visuals": {"id: acme\ncapabilities: [visuals, visuals]\n", `duplicate capability "visuals"`},
		"unknown, no data": {"id: acme\ncapabilities: [log, metrics]\n", `unknown capability "metrics"`},
		"unknown with ui":  {"id: acme\ncapabilities: [ui, agents]\n", `unknown capability "agents"`},
		"unknown with data": {
			"id: acme\ncapabilities: [themes, bogus]\nthemes:\n  families: [themes/a.theme.json]\n",
			`unknown capability "bogus"`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			var meta config.PluginMeta
			require.ErrorContains(t, meta.Load(strings.NewReader(tc.manifest)), tc.want)
			require.Empty(t, meta.ID, "a refused manifest changes nothing")
		})
	}
}

// A key that is present must hold a list of strings: a null entry or a null
// list is refused, never dropped. An absent key and an empty list both load
// with no capabilities.
func TestLoadCapabilityListShape(t *testing.T) {
	for name, manifest := range map[string]string{
		"null entry":       "id: acme\ncapabilities: [resource, null]\n",
		"only null entry":  "id: acme\ncapabilities: [null]\n",
		"number entry":     "id: acme\ncapabilities: [resource, 1]\n",
		"null list":        "id: acme\ncapabilities:\n",
		"scalar":           "id: acme\ncapabilities: resource\n",
		"nested sequence":  "id: acme\ncapabilities: [[resource]]\n",
		"null with themes": "id: acme\ncapabilities: [themes, ~]\nthemes: {families: [themes/a.theme.json]}\n",
	} {
		t.Run(name, func(t *testing.T) {
			var meta config.PluginMeta
			require.ErrorContains(t, meta.Load(strings.NewReader(manifest)), "capabilities must be a list of strings")
		})
	}
	for name, manifest := range map[string]string{"absent": "id: acme\n", "empty list": "id: acme\ncapabilities: []\n"} {
		t.Run(name, func(t *testing.T) {
			var meta config.PluginMeta
			require.NoError(t, meta.Load(strings.NewReader(manifest)))
			require.Empty(t, meta.Capabilities)
		})
	}
}

func TestLoadAcceptsEveryCapability(t *testing.T) {
	var meta config.PluginMeta
	manifest := "id: acme\ncapabilities: [" + strings.Join(capability.Names(), ", ") + "]\n" +
		"themes: {families: [themes/arctic.theme.json]}\nchecks: {packs: [checks/a.yaml]}\n" +
		"agent: {instructions: agent/instructions.md}\nviews: {files: [views/a.yaml]}\n"
	require.NoError(t, meta.Load(strings.NewReader(manifest)))
	require.Equal(t, capability.Names(), meta.Capabilities)
}

func TestCredentialAndLogV2SelectABackend(t *testing.T) {
	for _, name := range []string{"credential", "log.v2"} {
		var meta config.PluginMeta
		require.NoError(t, meta.Load(strings.NewReader("id: acme\ncapabilities: ["+name+"]\n")))
		require.True(t, meta.HasBackendCapabilities(), name)
		require.False(t, meta.HasUICapabilities(), name)
	}
}
