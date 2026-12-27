package sdk_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/testutil"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalsplugin "github.com/omniviewdev/plugin-sdk/pkg/signals/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	execsdk "github.com/omniviewdev/plugin-sdk/pkg/v1/exec"
	logsv1 "github.com/omniviewdev/plugin-sdk/pkg/v1/logs"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/metric"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/networker"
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
	require.NoError(t, logsv1.RegisterPlugin(p, logsv1.PluginOpts{}))
	require.NoError(t, metric.RegisterPlugin(p, metric.PluginOpts{}))
	require.NoError(t, networker.RegisterPlugin(p, networker.PluginOpts{}))
	require.NoError(t, signalsplugin.RegisterPlugin(p, untouchedSignals{}))
	switch os.Getenv(describeFault) {
	case "detection":
		sdk.RegisterResourcePlugin(p, featureProvider{err: errors.New("no features")})
	case "name":
		p.RegisterCapability("not a name", &execsdk.Plugin{})
	case "legacy":
		sdk.RegisterResourcePlugin(p, featureProvider{traits: []resourcev2.Feature{
			"bestEffortUpdates", resourcev2.FeatureHealth,
		}})
	case "actions":
		sdk.RegisterResourcePlugin(p, acting(t, "durée"))
	case "unlistable":
		sdk.RegisterResourcePlugin(p, acting(t, "two\nlines"))
	}
	p.Serve()
	// The test runner's own output is not the plugin's.
	os.Exit(0)
}

const describeFault = "OMNIVIEW_SDK_DESCRIBE_TEST_FAULT"

type untouchedSignals struct{}

func (untouchedSignals) Describe(context.Context, signals.DescribeRequest) (signals.Catalog, error) {
	touched()
	return signals.Catalog{}, nil
}

func (untouchedSignals) Query(context.Context, signals.QueryRequest) (signals.QueryResponse, error) {
	touched()
	return signals.QueryResponse{}, nil
}

// featureProvider states its own traits, or fails to.
type featureProvider struct {
	resourcev2.Provider
	traits []resourcev2.Feature
	err    error
}

func (f featureProvider) Features(context.Context) (resourcev2.FeatureSet, error) {
	return resourcev2.FeatureSet{Traits: f.traits}, f.err
}

// acting is a controller with an action of its connections, which takes one more parameter of the name given.
func acting(t *testing.T, more string) resourcev2.Provider {
	controller, err := resourcev2.NewController(resourcev2.Config[struct{}]{
		Catalog: func(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
			touched()
			return resourcev2.Catalog{}, nil
		},
		ConnectionActions: &resourcev2.ConnectionActionRegistration[struct{}]{
			Actions: []sdkaction.Descriptor{{
				ID: "drain", Label: "Drain", Description: "Drains a node.", Icon: "server",
				Scope: sdkaction.ScopeConnection, Effect: sdkaction.EffectRead,
				ParamsSchema: &sdkaction.Schema{
					Properties: map[string]sdkaction.SchemaProperty{
						"uid": {Type: sdkaction.SchemaString}, "name": {Type: sdkaction.SchemaString},
						"seconds": {Type: sdkaction.SchemaInteger}, more: {Type: sdkaction.SchemaString},
					},
					Required: []string{"name"},
				},
			}},
			Action: func(context.Context, *struct{}, resourcev2.ActionRequest) (resourcev2.Value, error) {
				touched()
				return resourcev2.Value{}, nil
			},
		},
	})
	require.NoError(t, err)
	return controller
}

// The declared actions are sent only to a reader that asks: one that reads the document strictly and does not know the
// member is sent it as before.
func TestDescribeListsActionsOnlyWhenAsked(t *testing.T) {
	asked := sdk.DescribeActionsEnvironment + "=1"
	var stdout bytes.Buffer
	require.NoError(t, describeAs(t, &stdout, describeFault+"=actions"))
	require.NotContains(t, stdout.String(), `"actions"`)

	stdout.Reset()
	require.NoError(t, describeAs(t, &stdout, describeFault+"=actions", asked))
	described, err := contract.ParseDescribe(stdout.Bytes())
	require.NoError(t, err)
	require.Equal(t, &[]contract.DescribedAction{{
		ID: "drain", Params: []string{"durée", "name", "seconds", "uid"}, Text: []string{"durée", "name", "uid"},
		Required: []string{"name"},
	}}, described.Actions)

	// A plugin that declares none says so; a provider that cannot say leaves the member out.
	stdout.Reset()
	require.NoError(t, describeAs(t, &stdout, asked))
	described, err = contract.ParseDescribe(stdout.Bytes())
	require.NoError(t, err)
	require.Equal(t, &[]contract.DescribedAction{}, described.Actions)
	stdout.Reset()
	require.NoError(t, describeAs(t, &stdout, describeFault+"=legacy", asked))
	require.NotContains(t, stdout.String(), `"actions"`)

	// Actions that cannot be written are said to be there, which an SDK that does not list them never says.
	for _, fault := range []string{"legacy", "unlistable"} {
		stdout.Reset()
		require.NoError(t, describeAs(t, &stdout, describeFault+"="+fault, asked))
		described, err = contract.ParseDescribe(stdout.Bytes())
		require.NoError(t, err)
		require.Nil(t, described.Actions, fault)
		require.True(t, described.ActionsUnlisted, fault)
	}
}

// describeAs runs the fixture plugin in a child with the variables set, and gives what it wrote and how it ended.
func describeAs(t *testing.T, stdout io.Writer, variables ...string) error {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDescribeHelperProcess$")
	cmd.Env = append(os.Environ(), append([]string{
		sdk.DescribeEnvironment + "=1", describeChild + "=1", "HOME=" + t.TempDir(),
		"OMNIVIEW_STATE_DIR=" + t.TempDir(), "OMNIVIEW_WORKSPACE_FILE=",
	}, variables...)...)
	cmd.Stdout = stdout
	return cmd.Run()
}

// Only a trait that the SDK's index can name is written.
func TestDescribeWritesKnownTraitsOnly(t *testing.T) {
	var stdout bytes.Buffer
	require.NoError(t, describeAs(t, &stdout, describeFault+"=legacy"))
	described, err := contract.ParseDescribe(stdout.Bytes())
	require.NoError(t, err)
	require.Equal(t, []string{"health"}, described.Traits.Resource)
}

// A run that cannot describe says so by its exit status and writes no document.
func TestAFailedDescribeExitsWithAFailure(t *testing.T) {
	for _, fault := range []string{"detection", "name"} {
		var stdout bytes.Buffer
		var exited *exec.ExitError
		require.ErrorAs(t, describeAs(t, &stdout, describeFault+"="+fault), &exited, fault)
		require.Empty(t, stdout.String(), fault)
	}
	readOnly, err := os.Open(os.DevNull)
	require.NoError(t, err)
	defer readOnly.Close()
	var exited *exec.ExitError
	require.ErrorAs(t, describeAs(t, readOnly), &exited, "standard output that cannot be written")
}

// A host starts a plugin with go-plugin's cookie, whatever else its own environment holds: that start is never a
// description.
func TestAStartByAHostIsNotADescribeRun(t *testing.T) {
	testutil.SetHome(t, t.TempDir())
	t.Setenv("OMNIVIEW_STATE_DIR", t.TempDir())
	t.Setenv("OMNIVIEW_WORKSPACE_FILE", "")
	t.Setenv(sdk.DescribeEnvironment, "1")
	t.Setenv(sdk.HandshakeConfig("not-installed").MagicCookieKey, "not-installed")
	sdk.RefuseStartByPanic(t)
	require.Panics(t, func() { sdk.NewPlugin(sdk.PluginOpts{ID: "not-installed"}) })
}

// A describe run prints what the plugin registered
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
	sdk.RefuseStartByPanic(t)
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
