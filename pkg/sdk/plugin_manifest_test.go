package sdk_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/hashicorp/go-hclog"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/testutil"
	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
)

// A newer Omniview or packager may write a key that this SDK has not heard of. The process of an installed plugin runs
// on: the host and ov, which decide what is installed, stay strict.
func TestNewPluginIgnoresAManifestKeyThatItDoesNotKnowAndSaysSo(t *testing.T) {
	home := t.TempDir()
	testutil.SetHome(t, home)
	t.Setenv("OMNIVIEW_STATE_DIR", "")
	t.Setenv("OMNIVIEW_WORKSPACE_FILE", "")
	dir := filepath.Join(home, ".omniview", "plugins", "newer-keys")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	write := func(manifest string) {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0o600))
	}
	var logged bytes.Buffer
	output, level := hclog.DefaultOutput, logging.Default()
	hclog.DefaultOutput = &logged
	t.Cleanup(func() { hclog.DefaultOutput = output; logging.SetDefault(level) })

	write("id: newer-keys\nversion: 1.0.0\nnot_yet: {a: hunter2}\ntelemetry:\n  later: hunter2\n")
	p := sdk.NewPlugin(sdk.PluginOpts{ID: "newer-keys"})
	require.Equal(t, "1.0.0", p.GetMeta().Version)
	require.Contains(t, logged.String(), "not_yet, telemetry.later")
	require.NotContains(t, logged.String(), "hunter2")

	write("id: another\nnot_yet: true\n")
	sdk.RefuseStartByPanic(t)
	require.PanicsWithValue(t, "plugin.yaml ID differs from requested plugin ID",
		func() { sdk.NewPlugin(sdk.PluginOpts{ID: "newer-keys"}) })
}
