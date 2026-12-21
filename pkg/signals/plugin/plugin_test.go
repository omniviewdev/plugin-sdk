package signalsplugin_test

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/hashicorp/go-plugin"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/omniviewdev/plugin-sdk/internal/testutil"
	logging "github.com/omniviewdev/plugin-sdk/log"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalsplugin "github.com/omniviewdev/plugin-sdk/pkg/signals/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
)

// newRegistrationPlugin builds the sdk.Plugin of an installed plugin that declares the signals capability, in a
// directory of its own.
func newRegistrationPlugin(t *testing.T) *sdk.Plugin {
	t.Helper()
	root := t.TempDir()
	testutil.SetHome(t, root)
	t.Setenv("OMNIVIEW_STATE_DIR", root)
	t.Setenv("OMNIVIEW_WORKSPACE_FILE", "")
	const id = "signals-registration-probe"
	dir := filepath.Join(root, "plugins", id)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	manifest := []byte("id: " + id + "\nversion: 1.0.0\ncapabilities: [signals]\n")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "plugin.yaml"), manifest, 0o600))
	oldLogger := logging.Default()
	t.Cleanup(func() { logging.SetDefault(oldLogger) })
	return sdk.NewPlugin(sdk.PluginOpts{ID: id})
}

func capabilities(p *sdk.Plugin) []string { return slices.Sorted(maps.Keys(p.GetPluginMap())) }

func TestRegisterPluginRegistersSignals(t *testing.T) {
	p := newRegistrationPlugin(t)
	require.NotContains(t, capabilities(p), signalsplugin.PluginID, "a plugin that registered no provider announces none")

	require.NoError(t, signalsplugin.RegisterPlugin(p, neverCalled(t)))
	require.Equal(t, "signals", signalsplugin.PluginID)
	require.Equal(t, signalsplugin.PluginID, string(capability.Signals))
	require.Equal(t, []string{"settings", "signals"}, capabilities(p))
	registered, ok := p.GetPluginMap()[signalsplugin.PluginID].(*signalsplugin.Plugin)
	require.True(t, ok)
	require.NotNil(t, registered.Impl)
	require.Implements(t, (*plugin.GRPCPlugin)(nil), registered)
}

func TestRegisteringRefusesWhatCannotWorkAndInstallsNothing(t *testing.T) {
	p := newRegistrationPlugin(t)
	require.Error(t, signalsplugin.RegisterPlugin(nil, neverCalled(t)), "a nil plugin")
	require.Error(t, signalsplugin.RegisterPlugin(p, nil), "a nil provider")
	require.NotContains(t, capabilities(p), signalsplugin.PluginID, "a refused registration announces nothing")
}

func TestAPluginServesTheSignalsServiceAndItsClientIsAProvider(t *testing.T) {
	p := newRegistrationPlugin(t)
	provider := &fake{t: t, describe: func(context.Context, signals.DescribeRequest) (signals.Catalog, error) {
		return validCatalog(), nil
	}}
	require.NoError(t, signalsplugin.RegisterPlugin(p, provider))

	registered, ok := p.GetPluginMap()[signalsplugin.PluginID].(plugin.GRPCPlugin)
	require.True(t, ok)
	conn := serve(t, func(s *grpc.Server) { require.NoError(t, registered.GRPCServer(nil, s)) })
	client, err := registered.GRPCClient(t.Context(), nil, conn)
	require.NoError(t, err)
	remote, ok := client.(signals.Provider)
	require.True(t, ok, "the client of the capability is a %T, which is not a provider", client)
	catalog, err := remote.Describe(t.Context(), validDescribe())
	require.NoError(t, err)
	require.Equal(t, validCatalog(), catalog)
}

// A provider that holds the connection's client gets it when the plugin binds one, as a logs provider does.
func TestTheConnectionContextIsForwardedToTheProvider(t *testing.T) {
	bound := &binder{fake: fake{t: t}}
	p := &signalsplugin.Plugin{Impl: bound}
	provider := resourcev2.ConnectionContextProvider(nil)
	p.BindConnectionContextProvider(provider)
	require.True(t, bound.bound)

	quiet := &signalsplugin.Plugin{Impl: neverCalled(t)}
	quiet.BindConnectionContextProvider(provider)
}

type binder struct {
	fake
	bound bool
}

func (b *binder) BindConnectionContextProvider(resourcev2.ConnectionContextProvider) { b.bound = true }
