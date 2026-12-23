package sdk_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/testutil"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	execsdk "github.com/omniviewdev/plugin-sdk/pkg/v1/exec"
	logsv2 "github.com/omniviewdev/plugin-sdk/pkg/v2/logs"
	pkgsettings "github.com/omniviewdev/plugin-sdk/settings"
)

const describeChild = "OMNIVIEW_SDK_DESCRIBE_TEST_CHILD"

// touched ends the child at once: a describe run calls no handler of the plugin.
func touched() { os.Exit(3) }

// TestDescribeHelperProcess is the fixture plugin, run only as a child of the tests below. It registers as a plugin's
// main does, and serves.
func TestDescribeHelperProcess(t *testing.T) {
	if os.Getenv(describeChild) != "1" {
		return
	}
	p := sdk.NewPlugin(sdk.PluginOpts{
		ID:       "describe-fixture",
		Settings: []pkgsettings.Setting{{ID: "probe", Type: pkgsettings.Text, Default: "a"}},
	})
	controller, err := resourcev2.NewController(resourcev2.Config[struct{}]{
		Catalog: func(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
			touched()
			return resourcev2.Catalog{}, nil
		},
		Lifecycle: &resourcev2.Lifecycle[struct{}]{
			LoadConnections: func(context.Context) ([]types.Connection, error) { touched(); return nil, nil },
			CreateClient: func(context.Context, types.Connection) (*struct{}, error) {
				touched()
				return &struct{}{}, nil
			},
			DestroyClient: func(context.Context, *struct{}) error { touched(); return nil },
		},
	})
	require.NoError(t, err)
	sdk.RegisterResourcePlugin(p, controller)
	require.NoError(t, execsdk.RegisterPlugin(p, execsdk.PluginOpts{}))
	require.NoError(t, logsv2.RegisterPlugin(p, logsv2.PluginOpts{}))
	require.NoError(t, credential.RegisterPlugin(p, credential.PluginOpts{
		Slots: []credential.Slot{{Name: "api", Accepts: []string{"core.bearer/v1"}}},
	}))
	p.Serve()
	// The test runner's own output is not the plugin's.
	os.Exit(0)
}

// A describe run prints what the plugin registered and does nothing else: it opens no state, reads no manifest, starts
// no go-plugin server, no profiler and no crash capture, whatever its environment asks for.
func TestDescribeTouchesNothing(t *testing.T) {
	home, state, temp, crashes := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	testutil.SetHome(t, home)
	t.Setenv("OMNIVIEW_STATE_DIR", state)
	t.Setenv("TMPDIR", temp)
	t.Setenv("OMNIVIEW_WORKSPACE_FILE", "")
	t.Setenv("OMNIVIEW_CRASH_DIR", crashes)
	t.Setenv("OMNIVIEW_PLUGIN_LOG_LEVEL", "debug")
	t.Setenv("OMNIVIEW_PLUGIN_PPROF_ENABLED", "true")
	t.Setenv(sdk.DescribeEnvironment, "1")
	t.Setenv(describeChild, "1")

	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDescribeHelperProcess$")
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	require.NoError(t, cmd.Run(), stderr.String())

	want, err := os.ReadFile(filepath.Join("testdata", "describe.golden.json"))
	require.NoError(t, err)
	require.Equal(t, string(want), stdout.String())
	described, err := contract.ParseDescribe(stdout.Bytes())
	require.NoError(t, err)
	require.Equal(t, "describe-fixture", described.ID)
	for _, dir := range []string{home, state, temp, crashes} {
		left, unread := os.ReadDir(dir)
		require.NoError(t, unread)
		require.Empty(t, left, dir)
	}
}

// Without the variable, or with another value, a plugin opens its state and reads its manifest as before: with none
// installed, it cannot start.
func TestAnotherValueIsAnOrdinaryStart(t *testing.T) {
	testutil.SetHome(t, t.TempDir())
	t.Setenv("OMNIVIEW_STATE_DIR", t.TempDir())
	t.Setenv("OMNIVIEW_WORKSPACE_FILE", "")
	for _, value := range []string{"", "0", "true"} {
		t.Setenv(sdk.DescribeEnvironment, value)
		require.Panics(t, func() { sdk.NewPlugin(sdk.PluginOpts{ID: "not-installed"}) }, "%q", value)
	}
	t.Setenv(sdk.DescribeEnvironment, "1")
	require.NotPanics(t, func() {
		p := sdk.NewPlugin(sdk.PluginOpts{ID: "not-installed"})
		require.Equal(t, "not-installed", p.GetPluginID())
	})
}
