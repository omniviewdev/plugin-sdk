package sdk

import (
	"testing"

	"github.com/stretchr/testify/require"

	pkgsettings "github.com/omniviewdev/plugin-sdk/settings"
)

func TestResolveSettingsPagesShorthandKeepsSliceOrder(t *testing.T) {
	pages, err := resolveSettingsPages(&PluginOpts{Settings: []pkgsettings.Setting{
		{ID: "zebra", Label: "Zebra"},
		{ID: "apple", Label: "Apple"},
	}})
	require.NoError(t, err)
	require.Len(t, pages, 1)
	require.Equal(t, "plugin", pages[0].ID)
	require.Equal(t, int32(1), pages[0].Settings["zebra"].Order)
	require.Equal(t, int32(2), pages[0].Settings["apple"].Order)
}

func TestResolveSettingsPages(t *testing.T) {
	root := pkgsettings.Category{Settings: map[string]pkgsettings.Setting{"a": {ID: "a"}}}
	child := pkgsettings.Category{
		ID: "child", Parent: "plugin", Settings: map[string]pkgsettings.Setting{"b": {ID: "b"}},
	}

	pages, err := resolveSettingsPages(&PluginOpts{SettingsPages: []pkgsettings.Category{root, child}})
	require.NoError(t, err)
	require.Equal(t, "plugin", pages[0].ID, "first page defaults to the root id")
	require.Equal(t, int32(1), pages[0].Order)
	require.Equal(t, int32(2), pages[1].Order)

	explicit := child
	explicit.Order = 9
	pages, err = resolveSettingsPages(&PluginOpts{SettingsPages: []pkgsettings.Category{root, explicit}})
	require.NoError(t, err)
	require.Equal(t, int32(9), pages[1].Order)

	for name, tc := range map[string]struct {
		opts PluginOpts
		want string
	}{
		"both": {
			PluginOpts{Settings: []pkgsettings.Setting{{ID: "x"}}, SettingsPages: []pkgsettings.Category{root}},
			"use one",
		},
		"wrong root id": {PluginOpts{SettingsPages: []pkgsettings.Category{{ID: "main"}}}, `must have ID "plugin"`},
		"child without parent": {PluginOpts{SettingsPages: []pkgsettings.Category{root,
			{ID: "child", Settings: map[string]pkgsettings.Setting{"b": {ID: "b"}}}}}, "must set Parent"},
		"unknown parent": {PluginOpts{SettingsPages: []pkgsettings.Category{root,
			{ID: "child", Parent: "ghost"}}}, `unknown parent "ghost"`},
		"duplicate setting": {PluginOpts{SettingsPages: []pkgsettings.Category{root,
			{ID: "child", Parent: "plugin", Settings: map[string]pkgsettings.Setting{"a": {ID: "a"}}}}}, `setting "a"`},
	} {
		t.Run(name, func(t *testing.T) {
			_, resolveErr := resolveSettingsPages(&tc.opts)
			require.ErrorContains(t, resolveErr, tc.want)
		})
	}
}

func TestResolveSettingsPagesShorthandIsValidated(t *testing.T) {
	_, err := resolveSettingsPages(&PluginOpts{Settings: []pkgsettings.Setting{{ID: "a"}, {ID: "a"}}})
	require.ErrorContains(t, err, `setting "a" is declared more than once`)

	_, err = resolveSettingsPages(&PluginOpts{Settings: []pkgsettings.Setting{{ID: "a", Group: "nope"}}})
	require.ErrorContains(t, err, `unknown group "nope"`)

	_, err = resolveSettingsPages(&PluginOpts{Settings: []pkgsettings.Setting{
		{ID: "a", VisibleWhen: &pkgsettings.Condition{Setting: "ghost"}},
	}})
	require.ErrorContains(t, err, `"ghost"`)
}

func TestResolveSettingsPagesKeepsRootFirst(t *testing.T) {
	root := pkgsettings.Category{Settings: map[string]pkgsettings.Setting{"a": {ID: "a"}}}
	for _, order := range []int32{1, -5} {
		child := pkgsettings.Category{ID: "advanced", Parent: "plugin", Order: order,
			Settings: map[string]pkgsettings.Setting{"b": {ID: "b"}}}
		_, err := resolveSettingsPages(&PluginOpts{SettingsPages: []pkgsettings.Category{root, child}})
		require.ErrorContains(t, err, "must exceed the root page's")
	}
}
