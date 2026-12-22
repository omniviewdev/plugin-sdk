package lifecycle

import (
	"context"

	"github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"

	activitypb "github.com/omniviewdev/plugin-sdk/proto/v1/activity"
	hostgraphpb "github.com/omniviewdev/plugin-sdk/proto/v1/hostgraph"
	lifecyclepb "github.com/omniviewdev/plugin-sdk/proto/v1/lifecycle"
)

// Plugin implements the go-plugin.Plugin interface for the lifecycle service.
// On the server side it registers the Server implementation.
// On the client side it returns a Client that wraps the gRPC stub.
type Plugin struct {
	plugin.Plugin

	// Impl is the concrete server implementation (set on plugin side).
	Impl *Server
}

// GRPCServer installs the lifecycle server supplied in Impl.
func (p *Plugin) GRPCServer(broker *plugin.GRPCBroker, s *grpc.Server) error {
	if err := validateCapabilities(p.Impl.Capabilities); err != nil {
		return err
	}
	p.Impl.broker = broker
	lifecyclepb.RegisterPluginLifecycleServer(s, p.Impl)
	activitypb.RegisterActivityBindingServer(s, &activityBindingServer{owner: p.Impl})
	hostgraphpb.RegisterHostGraphBindingServer(s, &hostGraphBindingServer{owner: p.Impl})
	return nil
}

// GRPCClient returns a lifecycle client using the supplied connection.
func (p *Plugin) GRPCClient(
	_ context.Context,
	broker *plugin.GRPCBroker,
	c *grpc.ClientConn,
) (any, error) {
	client := NewClient(lifecyclepb.NewPluginLifecycleClient(c))
	client.broker = broker
	client.activityClient = activitypb.NewActivityBindingClient(c)
	client.hostGraphClient = hostgraphpb.NewHostGraphBindingClient(c)
	return client, nil
}
