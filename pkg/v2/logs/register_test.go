package logsv2_test

import (
	"context"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	"github.com/omniviewdev/plugin-sdk/internal/testutil"
	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
	logsv1 "github.com/omniviewdev/plugin-sdk/pkg/v1/logs"
	logsv2 "github.com/omniviewdev/plugin-sdk/pkg/v2/logs"
)

const (
	v1Service = "omniview.sdk.logs.v1.LogPlugin"
	v2Service = "omniview.sdk.logs.v2.LogPlugin"
)

// newRegistrationPlugin builds the sdk.Plugin of an installed plugin that declares the two log
// capabilities, in a directory of its own.
func newRegistrationPlugin(t *testing.T) *sdk.Plugin {
	t.Helper()
	root := t.TempDir()
	testutil.SetHome(t, root)
	t.Setenv("OMNIVIEW_STATE_DIR", root)
	t.Setenv("OMNIVIEW_WORKSPACE_FILE", "")
	const id = "logs-registration-probe"
	dir := filepath.Join(root, "plugins", id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := []byte("id: " + id + "\nversion: 1.0.0\ncapabilities: [log, log.v2]\n")
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	oldLogger := logging.Default()
	t.Cleanup(func() { logging.SetDefault(oldLogger) })
	return sdk.NewPlugin(sdk.PluginOpts{ID: id})
}

func v2Opts() logsv2.PluginOpts {
	return logsv2.PluginOpts{
		Resources: map[string]logsv2.LogResource{"pods": {
			Resolve: func(*types.PluginContext, logsv2.ResolveRequest) (*logsv2.ResolveResult, error) {
				return &logsv2.ResolveResult{}, nil
			},
			Dimensions: []logsv2.SourceDimension{{Key: "container", Label: "Container"}},
		}},
		Kinds: map[string]logsv2.SourceKind{"container": {
			Open: func(*types.PluginContext, logsv2.OpenRequest) (io.ReadCloser, error) { return nil, io.EOF },
		}},
	}
}

func v1Opts() logsv1.PluginOpts {
	return logsv1.PluginOpts{Handlers: map[string]logsv1.Handler{"deployments": {
		Plugin: "probe", Resource: "deployments",
		Handler: func(*types.PluginContext, logsv1.LogStreamRequest) (io.ReadCloser, error) { return nil, io.EOF },
	}}}
}

func capabilities(p *sdk.Plugin) []string { return slices.Sorted(maps.Keys(p.GetPluginMap())) }

// serve registers every capability of the plugin on one server the way go-plugin does, and returns
// a connection to it, with the clients that each capability makes of it.
func serve(t *testing.T, p *sdk.Plugin) (*grpc.Server, map[string]any) {
	t.Helper()
	server := sdk.GRPCServerFactoryWithLogger(logging.NewNop(), nil)
	for name, capability := range p.GetPluginMap() {
		if grpcPlugin, ok := capability.(plugin.GRPCPlugin); ok && name != "settings" {
			if err := grpcPlugin.GRPCServer(nil, server); err != nil {
				t.Fatalf("serving %s: %v", name, err)
			}
		}
	}
	listener := bufconn.Listen(1 << 20)
	go func() { _ = server.Serve(listener) }()
	conn, err := grpc.NewClient("passthrough:///logs",
		append(sdk.GRPCDialOptionsWithLogger(logging.NewNop()),
			grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(); server.Stop(); listener.Close() })
	clients := map[string]any{}
	for name, capability := range p.GetPluginMap() {
		if grpcPlugin, ok := capability.(plugin.GRPCPlugin); ok && name != "settings" {
			client, err := grpcPlugin.GRPCClient(context.Background(), nil, conn)
			if err != nil {
				t.Fatalf("client of %s: %v", name, err)
			}
			clients[name] = client
		}
	}
	return server, clients
}

func TestAPluginThatRegistersV2AloneServesOnlyV2(t *testing.T) {
	p := newRegistrationPlugin(t)
	if err := logsv2.RegisterPlugin(p, v2Opts()); err != nil {
		t.Fatal(err)
	}
	if got, want := capabilities(p), []string{string(capability.LogV2), "settings"}; !slices.Equal(got, want) {
		t.Fatalf("capabilities %v, want %v", got, want)
	}
	if logsv2.PluginID != "log.v2" || p.GetPluginMap()[logsv2.PluginID] == nil {
		t.Fatalf("the capability is registered under %q", logsv2.PluginID)
	}
	if _, ok := p.GetPluginMap()[string(capability.Log)]; ok {
		t.Fatal("registering v2 registered v1 as well")
	}

	server, clients := serve(t, p)
	services := server.GetServiceInfo()
	if _, ok := services[v2Service]; !ok {
		t.Fatalf("the v2 service is not served: %v", slices.Collect(maps.Keys(services)))
	}
	if _, ok := services[v1Service]; ok {
		t.Fatal("the v1 service is served by a plugin that did not register v1")
	}
	provider, ok := clients[logsv2.PluginID].(logsv2.Provider)
	if !ok {
		t.Fatalf("the client of the capability is a %T, not a v2 provider", clients[logsv2.PluginID])
	}
	resources, err := provider.GetSupportedResources(types.NewPluginContext(context.Background(), "log", nil, nil, nil))
	if err != nil || len(resources) != 1 || resources[0].Resource != "pods" || len(resources[0].Dimensions) != 1 {
		t.Fatalf("resources %+v: %v", resources, err)
	}
}

func TestAPluginThatRegistersV1AndV2ServesBothWithoutACollision(t *testing.T) {
	p := newRegistrationPlugin(t)
	if err := logsv1.RegisterPlugin(p, v1Opts()); err != nil {
		t.Fatal(err)
	}
	if err := logsv2.RegisterPlugin(p, v2Opts()); err != nil {
		t.Fatal(err)
	}
	want := []string{string(capability.Log), string(capability.LogV2), "settings"}
	if got := capabilities(p); !slices.Equal(got, want) {
		t.Fatalf("capabilities %v, want %v", got, want)
	}
	if v1Plugin, v2Plugin := p.GetPluginMap()["log"], p.GetPluginMap()["log.v2"]; v1Plugin == v2Plugin {
		t.Fatal("the two capabilities are one plugin")
	}

	// A server cannot register two services of one name, so serving both proves they differ.
	server, clients := serve(t, p)
	services := server.GetServiceInfo()
	for _, name := range []string{v1Service, v2Service} {
		if _, ok := services[name]; !ok {
			t.Fatalf("service %s is not served: %v", name, slices.Collect(maps.Keys(services)))
		}
	}
	pctx := types.NewPluginContext(context.Background(), "log", nil, nil, nil)
	v1Provider, ok := clients["log"].(logsv1.Provider)
	if !ok {
		t.Fatalf("the v1 client is a %T", clients["log"])
	}
	if handlers := v1Provider.GetSupportedResources(pctx); len(handlers) != 1 || handlers[0].Resource != "deployments" {
		t.Fatalf("v1 handlers %+v", handlers)
	}
	v2Provider, ok := clients["log.v2"].(logsv2.Provider)
	if !ok {
		t.Fatalf("the v2 client is a %T", clients["log.v2"])
	}
	if resources, err := v2Provider.GetSupportedResources(pctx); err != nil || len(resources) != 1 || resources[0].Resource != "pods" {
		t.Fatalf("v2 resources %+v: %v", resources, err)
	}
}

func TestRegisteringV2RefusesWhatCannotWorkAndInstallsNothing(t *testing.T) {
	p := newRegistrationPlugin(t)
	if err := logsv2.RegisterPlugin(nil, v2Opts()); err == nil {
		t.Fatal("a nil plugin was registered")
	}
	broken := v2Opts()
	broken.Resources["pods"] = logsv2.LogResource{}
	if err := logsv2.RegisterPlugin(p, broken); err == nil {
		t.Fatal("a resource without a resolver was registered")
	}
	if _, ok := p.GetPluginMap()[logsv2.PluginID]; ok {
		t.Fatal("a refused registration installed the capability")
	}
}
