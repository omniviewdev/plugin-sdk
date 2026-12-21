package config_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
)

// A theme bundle declares themes and nothing but themes or visuals. It is a rule
// about theme files, not about whether a plugin has a process: a plugin with
// themes beside check packs is data-only and is not a theme bundle.
func TestIsThemeBundle(t *testing.T) {
	for _, tc := range []struct {
		name         string
		capabilities []string
		bundle       bool
		dataOnly     bool
	}{
		{"themes", []string{"themes"}, true, true},
		{"themes and visuals", []string{"themes", "visuals"}, true, true},
		{"visuals and themes", []string{"visuals", "themes"}, true, true},
		{"visuals alone", []string{"visuals"}, false, true},
		{"none", nil, false, false},
		{"themes and checks", []string{"themes", "checks"}, false, true},
		{"themes and agent", []string{"themes", "agent"}, false, true},
		{"themes and resource", []string{"themes", "resource"}, false, false},
		{"themes and ui", []string{"themes", "ui"}, false, false},
		{"resource", []string{"resource"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			meta := config.PluginMeta{Capabilities: tc.capabilities}
			require.Equal(t, tc.bundle, meta.IsThemeBundle())
			require.Equal(t, tc.dataOnly, meta.IsDataOnly())
		})
	}
}

func publishable() config.PluginMeta {
	return config.PluginMeta{
		ID: "acme-widgets", Version: "1.0.0", Name: "Widgets", Description: "Widgets for gadgets.",
		Repository: "https://acme.test/widgets", Website: "https://acme.test",
		Maintainers:  []config.PluginMaintainer{{Name: "Ada"}},
		Capabilities: []string{"resource"},
	}
}

func TestValidatePublishNamesEveryMissingKeyInOrder(t *testing.T) {
	require.NoError(t, publishable().ValidatePublish())

	for _, tc := range []struct {
		key    string
		remove func(*config.PluginMeta)
	}{
		{"id", func(m *config.PluginMeta) { m.ID = "" }},
		{"version", func(m *config.PluginMeta) { m.Version = "" }},
		{"name", func(m *config.PluginMeta) { m.Name = "" }},
		{"description", func(m *config.PluginMeta) { m.Description = "" }},
		{"repository", func(m *config.PluginMeta) { m.Repository = "" }},
		{"website", func(m *config.PluginMeta) { m.Website = "" }},
		{"maintainers", func(m *config.PluginMeta) { m.Maintainers = nil }},
		{"capabilities", func(m *config.PluginMeta) { m.Capabilities = nil }},
	} {
		t.Run(tc.key, func(t *testing.T) {
			meta := publishable()
			tc.remove(&meta)
			require.EqualError(t, meta.ValidatePublish(), "plugin.yaml: missing required keys: "+tc.key)
		})
	}

	require.EqualError(t, config.PluginMeta{}.ValidatePublish(),
		"plugin.yaml: missing required keys: id, version, name, description, repository, website, maintainers, capabilities")

	meta := publishable()
	meta.Version, meta.Website, meta.Capabilities = "", "", nil
	require.EqualError(t, meta.ValidatePublish(), "plugin.yaml: missing required keys: version, website, capabilities")
}

// The rules move as registry-cli applied them: id and version are trimmed, the
// other text keys are not.
func TestValidatePublishKeepsTheTrimRules(t *testing.T) {
	meta := publishable()
	meta.ID, meta.Version = " \t", "  "
	require.EqualError(t, meta.ValidatePublish(), "plugin.yaml: missing required keys: id, version")

	meta = publishable()
	meta.Name = " "
	require.NoError(t, meta.ValidatePublish())
}

// A theme bundle needs an id and a version. A bundle of themes and visuals
// carries no catalog text, and one with another capability does.
func TestValidatePublishAsksLessOfAThemeBundle(t *testing.T) {
	bundle := config.PluginMeta{
		ID: "acme-windward", Version: "0.1.0", Capabilities: []string{"visuals", "themes"},
		Themes: &config.ThemesSpec{Families: []string{"themes/windward.theme.json"}},
	}
	require.NoError(t, bundle.ValidatePublish())

	bundle.Version = ""
	require.EqualError(t, bundle.ValidatePublish(), "plugin.yaml: missing required keys: version")

	checks := config.PluginMeta{
		ID: "acme-windward", Version: "0.1.0", Capabilities: []string{"themes", "checks"},
		Themes: &config.ThemesSpec{Families: []string{"themes/windward.theme.json"}},
		Checks: &config.ChecksSpec{Packs: []string{"checks/core.yaml"}},
	}
	require.EqualError(t, checks.ValidatePublish(),
		"plugin.yaml: missing required keys: name, description, repository, website, maintainers")
}

// ValidatePublish runs Validate first, so a manifest that breaks a declaration
// rule gets a sentence for that, whatever else it lacks. The sentence names the
// key path and never a value: Validate's own text quotes values, and a publish
// error may reach a log.
func TestValidatePublishRunsValidateFirst(t *testing.T) {
	for _, tc := range []struct {
		name   string
		meta   func() config.PluginMeta
		keyAt  string
		secret string
	}{
		{"themes", func() config.PluginMeta {
			return config.PluginMeta{Capabilities: []string{"themes"}}
		}, "themes/roles", ""},
		{"capabilities", func() config.PluginMeta {
			meta := publishable()
			meta.Capabilities = []string{"resource", "hunter2-capability"}
			return meta
		}, "capabilities", "hunter2"},
		{"checks", func() config.PluginMeta {
			meta := publishable()
			meta.Capabilities = []string{"checks"}
			meta.Checks = &config.ChecksSpec{Packs: []string{"../hunter2.yaml"}}
			return meta
		}, "checks", "hunter2"},
		{"exports", func() config.PluginMeta {
			meta := publishable()
			meta.Exports = &config.ExportsSpec{Connections: &config.ConnectionExport{
				Operations: []string{"hunter2"}, ResourceTypes: []string{"widgets/*"},
			}}
			return meta
		}, "exports.connections", "hunter2"},
		{"requires operation", func() config.PluginMeta {
			meta := publishable()
			meta.Requires = &config.RequiresSpec{Connections: []config.ConnectionRequirement{{
				Plugin: "acme-gadgets", Operations: []string{"hunter2"}, ResourceTypes: []string{"gadgets/*"},
			}}}
			return meta
		}, "requires.connections", "hunter2"},
		{"requires owner", func() config.PluginMeta {
			meta := publishable()
			meta.Requires = &config.RequiresSpec{Connections: []config.ConnectionRequirement{{
				Plugin: "acme-widgets", Operations: []string{"get"}, ResourceTypes: []string{"gadgets/*"},
			}}}
			return meta
		}, "requires.connections", "acme-widgets"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			meta := tc.meta()
			require.Error(t, meta.Validate(), "the case must be one that Validate refuses")
			err := meta.ValidatePublish()
			require.EqualError(t, err, "plugin.yaml: declaration refused by Validate (at "+tc.keyAt+")")
			if tc.secret != "" {
				require.NotContains(t, err.Error(), tc.secret)
			}
		})
	}
}

// A manifest that passes Validate and lacks a key is told its missing keys, and
// one that fails Validate is not told both: Validate comes first.
func TestValidatePublishReportsValidateBeforeMissingKeys(t *testing.T) {
	meta := config.PluginMeta{Capabilities: []string{"resource", "resource"}}
	require.EqualError(t, meta.ValidatePublish(), "plugin.yaml: declaration refused by Validate (at capabilities)")
}
