package sdk //nolint:testpackage // Register through the plugin and bind its private process-wide host connections.

import (
	"context"
	"net"
	"testing"

	"github.com/hashicorp/go-plugin"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/config"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	rp "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostconnections"
)

// borrowingProvider declares one connection action that runs on the connection of another plugin.
type borrowingProvider struct {
	client chan error
}

func (*borrowingProvider) Catalog(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
	return resourcev2.Catalog{}, resourcev2.NewError("INTERNAL", "a delegated action never reads this catalog")
}

func (*borrowingProvider) GetActions(context.Context, resourcev2.AccessRoute, string) ([]sdkaction.Descriptor, error) {
	return []sdkaction.Descriptor{borrowDescriptor()}, nil
}

func borrowDescriptor() sdkaction.Descriptor {
	return sdkaction.Descriptor{
		ID: "borrow", Scope: sdkaction.ScopeConnection, Effect: sdkaction.EffectWrite, ConnectionOwner: "widgets",
	}
}

func (p *borrowingProvider) Action(ctx context.Context, request resourcev2.ActionRequest) (resourcev2.Value, error) {
	if request.DelegationToken != nil {
		return resourcev2.Value{}, resourcev2.NewError("INTERNAL", "provider received the bearer")
	}
	_, err := hostconnections.FromContext(ctx)
	p.client <- err
	return resourcev2.Value{Kind: "string", String: request.Route.Connection}, nil
}

// The plugin hands its process-wide host connection binding to the resource transport it registers, so that the
// provider of a delegated action finds the borrowed connection in its context, and no other call does.
func TestRegisterCapabilityBindsDelegatedActionsToTheProcessBinding(t *testing.T) {
	p := &Plugin{pluginMap: map[string]plugin.Plugin{}, meta: config.PluginMeta{ID: "consumer", Version: "1.0.0"}}
	provider := &borrowingProvider{client: make(chan error, 1)}
	registration := &rp.GRPCPlugin{Impl: provider}
	p.RegisterCapability(capability.Resource.String(), registration)

	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer(rp.ServerOptions()...)
	require.NoError(t, registration.GRPCServer(nil, server))
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	dial := func(context.Context, string) (net.Conn, error) { return listener.Dial() }
	conn, err := grpc.NewClient("passthrough:///resource",
		grpc.WithContextDialer(dial), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	client := rp.NewClient(conn)

	// Bind the process-wide callback connection, as the lifecycle service does when the host connects.
	hostConn, err := grpc.NewClient("passthrough:///callback",
		grpc.WithContextDialer(dial), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = hostConn.Close() })
	require.NoError(t, p.hostConnections.Bind(hostConn))

	request := resourcev2.ActionRequest{
		Route: resourcev2.AccessRoute{Connection: "borrowed"}, Action: "borrow", Input: resourcev2.Value{Kind: "null"},
	}
	descriptor, err := resourcev2.ResolveActionDescriptor(t.Context(), client, request, false)
	require.NoError(t, err, "the consumer has no connection or catalog of its own")
	require.Equal(t, borrowDescriptor(), *descriptor)
	request.ExpectedDescriptor = descriptor
	request.DelegationToken = resourcev2.DelegationToken("0123456789abcdef0123456789abcdef")
	_, err = client.Features(t.Context())
	require.NoError(t, err)
	value, err := client.ActionPrepared(t.Context(), request, resourcev2.ResourceType{})
	require.NoError(t, err)
	require.Equal(t, "borrowed", value.String)
	require.NoError(t, <-provider.client, "the provider finds the borrowed connection in its context")
}
