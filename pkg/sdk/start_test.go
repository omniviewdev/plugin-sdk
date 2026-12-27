package sdk_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/testutil"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
)

// startChild marks the process of the test below that starts a plugin.
const startChild = "OMNIVIEW_SDK_TEST_START_CHILD"

// A plugin that is run outside the app has no manifest installed. Its author reads what is missing and where, not the
// stack of a panic.
func TestAPluginWithNoInstalledManifestSaysSoAndEnds(t *testing.T) {
	if os.Getenv(startChild) != "" {
		sdk.NewPlugin(sdk.PluginOpts{ID: "notes"})
		return
	}
	for name, installed := range map[string][]string{
		"no state folder": nil,
		"no manifest":     {".omniview", "plugins", "notes"},
	} {
		t.Run(name, func(t *testing.T) {
			home, err := filepath.EvalSymlinks(t.TempDir())
			require.NoError(t, err)
			testutil.SetHome(t, home)
			t.Setenv("OMNIVIEW_STATE_DIR", "")
			t.Setenv("OMNIVIEW_WORKSPACE_FILE", "")
			require.NoError(t, os.MkdirAll(filepath.Join(append([]string{home}, installed...)...), 0o700))
			command := exec.CommandContext(t.Context(), os.Args[0],
				"-test.run=^TestAPluginWithNoInstalledManifestSaysSoAndEnds$")
			command.Env = append(os.Environ(), startChild+"=1")
			var stderr bytes.Buffer
			command.Stderr = &stderr

			var exited *exec.ExitError
			require.ErrorAs(t, command.Run(), &exited)
			require.Equal(t, 1, exited.ExitCode(), stderr.String())
			require.NotContains(t, stderr.String(), "goroutine ")
			require.NotContains(t, stderr.String(), "panic:")
			require.Contains(t, stderr.String(), `plugin "notes" cannot start: `)
			require.Contains(t, stderr.String(), filepath.Join(home, ".omniview", "plugins", "notes", "plugin.yaml"))
		})
	}
}
