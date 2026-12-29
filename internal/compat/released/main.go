// Command released is one side of a call, built on an SDK that is released: a host that reads a plugin of this SDK,
// or a plugin that a host of this SDK reads. Each .mod file here names one release; compat_test.go builds them.
// It uses only what the oldest of them has.
package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/interceptors"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourceplugin "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalsplugin "github.com/omniviewdev/plugin-sdk/pkg/signals/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/networker"
)

func main() {
	var err error
	switch os.Args[1] {
	case "describe":
		err = describe()
	case "host":
		err = host(os.Args[2])
	case "plugin":
		err = plugin()
	case "write":
		err = write(os.Args[2])
	}
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
}

// describe writes every message that this release knows.
func describe() error {
	var files descriptorpb.FileDescriptorSet
	protoregistry.GlobalFiles.RangeFiles(func(file protoreflect.FileDescriptor) bool {
		files.File = append(files.File, protodesc.ToFileDescriptorProto(file))
		return true
	})
	encoded, err := proto.Marshal(&files)
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(encoded)
	return err
}

// host makes the calls whose answers may hold a new field, and says which of them it refused.
func host(address string) error {
	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(sdk.ClientPluginContextInterceptor(nil)))
	if err != nil {
		return err
	}
	ctx := context.Background()
	raw, err := (&networker.Plugin{}).GRPCClient(ctx, nil, conn)
	if err != nil {
		return err
	}
	sessions, resources := raw.(*networker.PluginClient), resourceplugin.NewClient(conn)
	pctx := &types.PluginContext{RequestID: "compat", Context: ctx}
	var failed []error
	call := func(name string, err error) {
		if err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", name, err))
		}
	}
	_, err = resources.Features(ctx)
	call("features", err)
	catalog, err := resources.Catalog(ctx, resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: "one"}})
	call("catalog", err)
	if len(catalog.Types) == 0 {
		call("catalog", errors.New("no types"))
	}
	actions, err := resources.GetActions(resourcev2.WithCatalogRevision(ctx, catalog.Revision),
		resourcev2.AccessRoute{Connection: "one"}, "thing")
	call("actions", err)
	if len(actions) == 0 {
		call("actions", errors.New("none"))
	}
	// A run that ends in a refusal with its proof: a release that did not ask for the proof is sent none.
	events := make(chan action.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation], 2)
	call("stream", resources.StreamAction(resourcev2.WithCatalogRevision(ctx, catalog.Revision), resourcev2.ActionRequest{
		Route: resourcev2.AccessRoute{Connection: "one"}, Action: "rebuild",
		Input: resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{}},
	}, events))
	if len(events) != 2 {
		call("stream", fmt.Errorf("%d events", len(events)))
	}
	for name, ask := range map[string]func(context.Context, string) (types.ConnectionStatus, error){
		"start connection": resources.StartConnection, "check connection": resources.CheckConnection,
		"connection state": resources.GetConnectionStatus,
	} {
		status, askErr := ask(ctx, "one")
		call(name, askErr)
		if askErr == nil && status.Status != types.ConnectionStatusPending {
			call(name, fmt.Errorf("status %q", status.Status))
		}
	}
	// A start and a check that find another system: a release is sent the class, and nothing of what was found.
	for name, ask := range map[string]func(context.Context, string) (types.ConnectionStatus, error){
		"start moved": resources.StartConnection, "check moved": resources.CheckConnection,
	} {
		if _, err = ask(ctx, "moved"); resourcev2.ErrorCode(err) != "RESET_REQUIRED" {
			call(name, fmt.Errorf("its class is not RESET_REQUIRED: %w", err))
		}
	}
	list, err := sessions.ListPortForwardSessions(pctx)
	call("list sessions", err)
	if len(list) == 0 {
		call("list sessions", errors.New("none"))
	}
	_, err = sessions.FindPortForwardSessions(pctx, networker.FindPortForwardSessionRequest{})
	call("find sessions", err)
	for _, session := range list {
		_, err = sessions.GetPortForwardSession(pctx, session.ID)
		call("get session", err)
	}
	// A refused start has its class, whatever else the plugin says of it.
	_, err = sessions.StartPortForwardSession(pctx, startOf("refused"))
	if resourcev2.ErrorCode(err) != "UNAVAILABLE" {
		call("refused start", fmt.Errorf("its class is not UNAVAILABLE: %w", err))
	}
	found, err := signalsplugin.NewClient(conn).FindSources(ctx, findRequest())
	call("find sources", err)
	// A release reads all that it is sent, or as many as it takes, and says then that there are more.
	if n := len(found.Sources); n < signals.MaxFoundSources || n == signals.MaxFoundSources && !found.More {
		call("find sources", fmt.Errorf("%d sources, more %v", len(found.Sources), found.More))
	}
	return errors.Join(failed...)
}

func startOf(key string) networker.PortForwardSessionOptions {
	return networker.PortForwardSessionOptions{
		Protocol: networker.PortForwardProtocolTCP, ConnectionType: networker.PortForwardConnectionTypeResource,
		Connection: networker.PortForwardResourceConnection{PluginID: "compat", ResourceKey: key, ResourceID: "one"},
		RemotePort: 80,
	}
}

func findRequest() signals.FindSourcesRequest {
	return signals.FindSourcesRequest{Connection: "one", Deadline: 5 * time.Second}
}

// finder is a signals provider that only says what a connection holds.
type finder struct{ signals.Provider }

func (finder) FindSources(context.Context, signals.FindSourcesRequest) (signals.FoundSources, error) {
	return signals.FoundSources{Sources: []signals.FoundSource{{Type: "prometheus", Name: "prometheus"}}}, nil
}

type connections struct{}

func (connections) WithConnection(
	ctx context.Context, route resourcev2.AccessRoute, fn func(context.Context, types.Connection) error,
) error {
	return fn(ctx, types.Connection{ID: route.Connection})
}

// plugin serves until it is killed, and writes its address first.
func plugin() error {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	forward := func(
		context.Context, *types.PluginContext, networker.ResourcePortForwardHandlerOpts,
	) (*networker.ForwarderResult, error) {
		ready := make(chan struct{})
		close(ready)
		return &networker.ForwarderResult{Ready: ready, ErrCh: make(chan error)}, nil
	}
	refuse := func(
		context.Context, *types.PluginContext, networker.ResourcePortForwardHandlerOpts,
	) (*networker.ForwarderResult, error) {
		return nil, resourcev2.NewError("UNAVAILABLE", "")
	}
	manager := networker.NewManager(networker.ManagerConfig{}, networker.PluginOpts{
		ResourceForwarders: map[string]networker.ResourceForwarder{
			"thing": networker.ResourceForwarderFunc(forward), "refused": networker.ResourceForwarderFunc(refuse),
		},
	})
	server := grpc.NewServer(append(resourceplugin.ServerOptions(), grpc.UnaryInterceptor(interceptors.UnaryPluginContext()))...)
	if err = (&networker.Plugin{Impl: manager}).GRPCServer(nil, server); err != nil {
		return err
	}
	resourceplugin.RegisterServer(server, provider{})
	signalsplugin.RegisterServer(server, finder{}, signalsplugin.WithConnections(connections{}))
	_, err = manager.StartResourcePortForwardSession(&types.PluginContext{Context: context.Background()},
		startOf("thing"))
	if err != nil {
		return err
	}
	fmt.Println(listener.Addr())
	return server.Serve(listener)
}

type provider struct{}

func (provider) Catalog(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
	return resourcev2.Catalog{
		Provider: "compat", Revision: "1",
		Coverage: resourcev2.Coverage{Kind: "complete", Paths: []string{}},
		Types: []resourcev2.ResourceType{{
			Type:               "thing",
			IdentityDimensions: []resourcev2.Dimension{},
			QueryDimensions:    []resourcev2.Dimension{},
			Representations:    []resourcev2.Representation{{ID: "document", Revision: "1"}},
			Capabilities:       []resourcev2.Capability{},
		}},
	}, nil
}

func (provider) LoadConnections(context.Context) ([]types.Connection, error) {
	return []types.Connection{{ID: "one"}}, nil
}

func (provider) GetConnection(_ context.Context, id string) (types.Connection, error) {
	return types.Connection{ID: id}, nil
}

func (provider) StartConnection(_ context.Context, id string) (types.ConnectionStatus, error) {
	if id == "moved" {
		return types.ConnectionStatus{}, resourcev2.NewError("RESET_REQUIRED", "")
	}
	return pending(id), nil
}

func (provider) StopConnection(_ context.Context, id string) (types.Connection, error) {
	return types.Connection{ID: id}, nil
}

func (provider) CheckConnection(_ context.Context, id string) (types.ConnectionStatus, error) {
	if id == "moved" {
		return types.ConnectionStatus{}, resourcev2.NewError("RESET_REQUIRED", "")
	}
	return pending(id), nil
}

func (provider) GetConnectionStatus(_ context.Context, id string) (types.ConnectionStatus, error) {
	return pending(id), nil
}

func pending(id string) types.ConnectionStatus {
	return types.ConnectionStatus{Connection: &types.Connection{ID: id}, Status: types.ConnectionStatusPending}
}

func (provider) GetActions(context.Context, resourcev2.AccessRoute, string) ([]action.Descriptor, error) {
	return []action.Descriptor{{ID: "restart", Label: "Restart", Scope: action.ScopeInstance, Effect: action.EffectWrite}}, nil
}

// write makes the writes of this release on a plugin whose types have only the handlers of today, and says what became
// of each.
func write(address string) error {
	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(sdk.ClientPluginContextInterceptor(nil)))
	if err != nil {
		return err
	}
	c, ctx, route := resourceplugin.NewClient(conn), context.Background(), resourcev2.AccessRoute{Connection: "one"}
	catalog, err := c.Catalog(ctx, resourcev2.CatalogRequest{Route: route})
	if err != nil {
		return err
	}
	ctx = resourcev2.WithCatalogRevision(ctx, catalog.Revision)
	for _, typ := range []string{"named", "serverNamed", "goesOn", "overwrites"} {
		for _, verb := range []string{"create", "update", "delete"} {
			record, err := c.Mutate(ctx, resourcev2.MutationRequest{
				Route: route, Operation: verb, Input: resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{}},
				Reference: resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{Provider: "compat", Authority: "h", Type: typ, ID: "x"}},
			})
			unknown := false
			var marked interface{ ActionOutcomeUnknown() bool }
			if errors.As(err, &marked) {
				unknown = marked.ActionOutcomeUnknown()
			}
			fmt.Printf("%s %s: record %q, error %q, unknown %v\n", typ, verb, record.Reference.Address.ID, resourcev2.ErrorCode(err), unknown)
		}
	}
	return nil
}
