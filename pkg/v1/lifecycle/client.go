// Package lifecycle exposes plugin identity, declared capabilities, and process readiness over gRPC.
package lifecycle

import (
	"context"
	"errors"
	"sync"

	"github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/omniviewdev/plugin-sdk/internal/brokerbind"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	rp "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostconnections"
	activitypb "github.com/omniviewdev/plugin-sdk/proto/v1/activity"
	hostgraphpb "github.com/omniviewdev/plugin-sdk/proto/v1/hostgraph"
	lifecyclepb "github.com/omniviewdev/plugin-sdk/proto/v1/lifecycle"
)

// Client wraps the generated gRPC client for the PluginLifecycle service.
type Client struct {
	client         lifecyclepb.PluginLifecycleClient
	broker         *plugin.GRPCBroker
	activityClient activitypb.ActivityBindingClient
	// hostGraphClient binds the host graph service to the plugin process.
	hostGraphClient hostgraphpb.HostGraphBindingClient
}

// NewClient creates a properly initialized lifecycle Client.
func NewClient(c lifecyclepb.PluginLifecycleClient) *Client {
	return &Client{client: c}
}

// GetInfo returns plugin identity and protocol metadata, or an error for an uninitialized client.
func (c *Client) GetInfo(ctx context.Context) (*lifecyclepb.GetInfoResponse, error) {
	if c == nil || c.client == nil {
		return nil, errors.New("lifecycle client not initialized")
	}
	return c.client.GetInfo(ctx, &emptypb.Empty{})
}

// GetCapabilities returns declared transports, not authorization or per-resource operation support.
func (c *Client) GetCapabilities(ctx context.Context) (*lifecyclepb.GetCapabilitiesResponse, error) {
	if c == nil || c.client == nil {
		return nil, errors.New("lifecycle client not initialized")
	}
	return c.client.GetCapabilities(ctx, &emptypb.Empty{})
}

// HealthCheck queries process serving status, not native connection health.
func (c *Client) HealthCheck(ctx context.Context) (*lifecyclepb.HealthCheckResponse, error) {
	if c == nil || c.client == nil {
		return nil, errors.New("lifecycle client not initialized")
	}
	return c.client.HealthCheck(ctx, &emptypb.Empty{})
}

// GetProfilingStatus queries the profiler owned by the plugin process.
func (c *Client) GetProfilingStatus(ctx context.Context) (*lifecyclepb.ProfilingStatusResponse, error) {
	if c == nil || c.client == nil {
		return nil, errors.New("lifecycle client not initialized")
	}
	return c.client.GetProfilingStatus(ctx, &emptypb.Empty{})
}

// GetDiagnostics pulls the plugin's measurement snapshot. Older plugins return
// codes.Unimplemented.
func (c *Client) GetDiagnostics(ctx context.Context, maxSchemaVersion uint32) (*lifecyclepb.GetDiagnosticsResponse, error) {
	if c == nil || c.client == nil {
		return nil, errors.New("lifecycle client not initialized")
	}
	return c.client.GetDiagnostics(ctx, &lifecyclepb.GetDiagnosticsRequest{MaxSchemaVersion: maxSchemaVersion})
}

// GetSensitiveLiterals pulls the literals the plugin has seen this session.
// A plugin without the RPC answers codes.Unimplemented; that returns an empty
// response and no error. Callers must never log the values.
func (c *Client) GetSensitiveLiterals(ctx context.Context) (*lifecyclepb.GetSensitiveLiteralsResponse, error) {
	if c == nil || c.client == nil {
		return nil, errors.New("lifecycle client not initialized")
	}
	response, err := c.client.GetSensitiveLiterals(ctx, &lifecyclepb.GetSensitiveLiteralsRequest{})
	if status.Code(err) == codes.Unimplemented {
		return &lifecyclepb.GetSensitiveLiteralsResponse{}, nil
	}
	if err != nil {
		return nil, err
	}
	return response, nil
}

// BindHostServices negotiates the callback service for this plugin process.
func (c *Client) BindHostServices(ctx context.Context, brokerID uint32, version uint32) (uint32, error) {
	if c == nil || c.client == nil {
		return 0, errors.New("lifecycle client not initialized")
	}
	response, err := c.client.BindHostServices(ctx, &lifecyclepb.BindHostServicesRequest{HostConnectionsBrokerId: brokerID, Version: version})
	if err != nil {
		return 0, err
	}
	return response.GetVersion(), nil
}

// ServeHostConnections binds a callback server to this plugin process.
// The caller must invoke stop when the process or its grants retire.
// The context bounds binding only; stop owns the accepted server's lifetime.
// A binding error can follow remote acceptance. Retire the process on error
// instead of retrying a binding whose outcome is uncertain.
// The context must have a deadline: the bind waits for any other bind of the process, and for the plugin's connection.
func (c *Client) ServeHostConnections(ctx context.Context, service hostconnections.Service) (stop func(), err error) {
	if c == nil || c.client == nil || c.broker == nil || service == nil {
		return nil, errors.New("host connections broker is unavailable")
	}
	return c.serveCallback(ctx, func(server *grpc.Server) {
		hostconnections.RegisterServer(server, service)
	}, c.BindHostServices, contract.HostConnectionsWire, rp.ServerOptions()...)
}

func (c *Client) serveCallback(ctx context.Context, register func(*grpc.Server),
	bind func(context.Context, uint32, uint32) (uint32, error), expected uint32, opts ...grpc.ServerOption,
) (func(), error) {
	var mutex sync.Mutex
	var once sync.Once
	var server *grpc.Server
	stopped := false
	stop := func() {
		once.Do(func() {
			mutex.Lock()
			stopped = true
			current := server
			mutex.Unlock()
			if current != nil {
				current.Stop()
			}
		})
	}
	release, err := brokerbind.Lock(ctx, c.broker)
	if err != nil {
		return nil, err
	}
	defer release()
	connected := newArrival()
	brokerID := c.broker.NextId()
	ready := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.broker.AcceptAndServe(brokerID, func(options []grpc.ServerOption) *grpc.Server {
			current := grpc.NewServer(append(append(options, opts...), grpc.StatsHandler(connected))...)
			register(current)
			mutex.Lock()
			server = current
			alreadyStopped := stopped
			mutex.Unlock()
			if alreadyStopped {
				current.Stop()
			}
			close(ready)
			return current
		})
	}()
	select {
	case <-ready:
	case <-done:
		stop()
		return nil, errors.New("host callback server could not start")
	case <-ctx.Done():
		stop()
		return nil, ctx.Err()
	}
	version, err := bind(ctx, brokerID, expected)
	if err != nil {
		stop()
		return nil, err
	}
	if version != expected {
		stop()
		return nil, errors.New("unsupported host callback version")
	}
	if err = connected.wait(ctx, done); err != nil {
		stop()
		return nil, err
	}
	return stop, nil
}
