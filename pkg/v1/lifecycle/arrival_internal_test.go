package lifecycle

import (
	"context"
	"errors"
	"runtime"
	"testing"

	goplugin "github.com/hashicorp/go-plugin"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/omniviewdev/plugin-sdk/internal/brokerbind"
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

func dispense(t *testing.T, client goplugin.ClientProtocol) *Client {
	t.Helper()
	raw, err := client.Dispense("lifecycle")
	require.NoError(t, err)
	host, ok := raw.(*Client)
	require.True(t, ok)
	return host
}

type bound struct {
	stop func()
	err  error
}

// untilWaiting returns once a second bind waits for the broker's slot. One that ends meanwhile, or that reaches the
// plugin (asked), did not wait for it.
func untilWaiting(t *testing.T, broker any, second <-chan bound, asked <-chan struct{}) {
	t.Helper()
	for brokerbind.Users(broker) < 2 {
		select {
		case r := <-second:
			t.Fatalf("bound while another bind held the broker: %v", r.err)
		case <-asked:
			t.Fatal("the second bind was on its way beside the first")
		default:
			runtime.Gosched()
		}
	}
}

// While the broker's slot is held, a bind takes nothing from the broker and ends with its context.
func TestABindWaitsForTheBrokerNoLongerThanItsContext(t *testing.T) {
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
			host := dispense(t, client)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			host.activityClient = silentActivities{answered: cancel}
			host.client = silentLifecycle{answered: cancel}
			host.hostGraphClient = silentHostGraph{answered: cancel}
			release, err := brokerbind.Lock(t.Context(), host.broker)
			require.NoError(t, err)
			defer release()
			before := host.broker.NextId()

			second := make(chan bound, 1)
			go func() {
				stop, serveErr := serve(ctx, host)
				second <- bound{stop, serveErr}
			}()
			untilWaiting(t, host.broker, second, nil)
			cancel()
			r := <-second

			require.ErrorIs(t, r.err, context.Canceled)
			require.Nil(t, r.stop)
			require.Equal(t, before+1, host.broker.NextId(), "the bind that never had the broker took an id of it")
		})
	}
}

type heldActivities struct {
	activitypb.ActivityBindingClient
	entered chan struct{}
	release <-chan struct{}
}

func (h heldActivities) Bind(
	context.Context, *activitypb.BindRequest, ...grpc.CallOption,
) (*activitypb.BindResponse, error) {
	close(h.entered)
	<-h.release
	return nil, errors.New("refused")
}

// Every Dispense makes a client of its own: the binds of two of them follow one another all the same.
func TestTwoClientsOfOneProcessBindOneAfterTheOther(t *testing.T) {
	client, _ := goplugin.TestPluginGRPCConn(t, true, goplugin.PluginSet{"lifecycle": &Plugin{Impl: &Server{}}})
	t.Cleanup(func() { _ = client.Close() })
	first, second := dispense(t, client), dispense(t, client)
	require.NotSame(t, first, second)
	release := make(chan struct{})
	a := heldActivities{entered: make(chan struct{}), release: release}
	b := heldActivities{entered: make(chan struct{}), release: release}
	first.activityClient, second.activityClient = a, b
	bind := func(c *Client) <-chan bound {
		done := make(chan bound, 1)
		go func() {
			stop, err := c.ServeActivities(t.Context(), &activity.Binding{})
			done <- bound{stop, err}
		}()
		return done
	}

	firstDone := bind(first)
	<-a.entered
	secondDone := bind(second)
	untilWaiting(t, second.broker, secondDone, b.entered)
	close(release)

	require.Error(t, (<-firstDone).err)
	<-b.entered
	require.Error(t, (<-secondDone).err)
}
