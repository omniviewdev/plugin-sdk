package sdk

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/testutil"
	logging "github.com/omniviewdev/plugin-sdk/log"
	pkgsettings "github.com/omniviewdev/plugin-sdk/settings"
)

func TestNewPluginConnectionOverridableDeclaration(t *testing.T) {
	testutil.SetHome(t, t.TempDir())
	t.Setenv("OMNIVIEW_STATE_DIR", "")
	t.Setenv("OMNIVIEW_WORKSPACE_FILE", "")
	writeTestPluginYAML(t, os.Getenv("HOME"), "overridable-plugin")
	oldDefault := logging.Default()
	t.Cleanup(func() { logging.SetDefault(oldDefault) })

	for name, setting := range map[string]pkgsettings.Setting{
		"sensitive":        {ID: "s", Sensitive: true},
		"password":         {ID: "s", Type: pkgsettings.Password},
		"requires restart": {ID: "s", RequiresRestart: true},
	} {
		setting.ConnectionOverridable = true
		opts := PluginOpts{ID: "overridable-plugin", Settings: []pkgsettings.Setting{setting}}
		require.Panics(t, func() { NewPlugin(opts) }, name)
	}

	p := NewPlugin(PluginOpts{ID: "overridable-plugin", Settings: []pkgsettings.Setting{
		{ID: "image", Type: pkgsettings.Text, Default: "busybox", ConnectionOverridable: true},
	}})
	_, ok := p.SettingsProvider.(pkgsettings.OverridesProvider)
	assert.True(t, ok, "the plugin's provider holds per-connection values")
}
