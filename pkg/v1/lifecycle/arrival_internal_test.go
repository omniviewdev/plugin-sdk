package lifecycle

import (
	"context"
	"testing"

	goplugin "github.com/hashicorp/go-plugin"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/omniviewdev/plugin-sdk/pkg/activity"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostconnections"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostgraph/hostgraphtest"
	activitypb "github.com/omniviewdev/plugin-sdk/proto/v1/activity"
	hostgraphpb "github.com/omniviewdev/plugin-sdk/proto/v1/hostgraph"
	lifecyclepb "github.com/omniviewdev/plugin-sdk/proto/v1/lifecycle"
)

// The plugin that answers a bind here never dials, and the host's context ends as it answers: a bind that does not
// wait for the connection reports success.
type silentActivities struct {
	activitypb.ActivityBindingClient
	answered context.CancelFunc
}

func (s silentActivities) Bind(
	context.Context, *activitypb.BindRequest, ...grpc.CallOption,
) (*activitypb.BindResponse, error) {
	s.answered()
	return &activitypb.BindResponse{Version: contract.ActivityWire}, nil
}

type silentLifecycle struct {
	lifecyclepb.PluginLifecycleClient
	answered context.CancelFunc
}

func (s silentLifecycle) BindHostServices(
	context.Context, *lifecyclepb.BindHostServicesRequest, ...grpc.CallOption,
) (*lifecyclepb.BindHostServicesResponse, error) {
	s.answered()
	return &lifecyclepb.BindHostServicesResponse{Version: contract.HostConnectionsWire}, nil
}

type silentHostGraph struct {
	hostgraphpb.HostGraphBindingClient
	answered context.CancelFunc
}

func (s silentHostGraph) Bind(
	context.Context, *hostgraphpb.BindRequest, ...grpc.CallOption,
) (*hostgraphpb.BindResponse, error) {
	s.answered()
	return &hostgraphpb.BindResponse{Version: contract.HostGraphWire}, nil
}

func TestACallbackIsNotBoundBeforeThePluginHasConnected(t *testing.T) {
	for name, serve := range map[string]func(context.Context, *Client) (func(), error){
		"activities": func(ctx context.Context, c *Client) (func(), error) {
			return c.ServeActivities(ctx, &activity.Binding{})
		},
		"host connections": func(ctx context.Context, c *Client) (func(), error) {
			return c.ServeHostConnections(ctx, struct{ hostconnections.Service }{})
		},
		"host graph": func(ctx context.Context, c *Client) (func(), error) {
			return c.ServeHostGraph(ctx, hostgraphtest.New(t, hostgraphtest.Plugin).Service())
		},
	} {
		t.Run(name, func(t *testing.T) {
			client, _ := goplugin.TestPluginGRPCConn(t, true, goplugin.PluginSet{"lifecycle": &Plugin{Impl: &Server{}}})
			t.Cleanup(func() { _ = client.Close() })
			raw, err := client.Dispense("lifecycle")
			require.NoError(t, err)
			host, ok := raw.(*Client)
			require.True(t, ok)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			host.activityClient = silentActivities{answered: cancel}
			host.client = silentLifecycle{answered: cancel}
			host.hostGraphClient = silentHostGraph{answered: cancel}

			stop, err := serve(ctx, host)

			require.ErrorIs(t, err, context.Canceled)
			require.Nil(t, stop)
		})
	}
}
