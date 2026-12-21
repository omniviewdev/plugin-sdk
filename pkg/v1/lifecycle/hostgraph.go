package lifecycle

import (
	"context"
	"errors"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostgraph"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/hostgraph"
)

// hostGraphBindingServer is the plugin side of the host graph binding: it accepts the callback server the host opened,
// once, for the plugin process.
type hostGraphBindingServer struct {
	pb.UnimplementedHostGraphBindingServer
	owner *Server
}

// Bind dials the broker connection of the host's HostGraph server and hands it to the process-scoped binding. It
// accepts one binding of the version this SDK speaks.
func (s *hostGraphBindingServer) Bind(_ context.Context, req *pb.BindRequest) (*pb.BindResponse, error) {
	owner := s.owner
	owner.mu.Lock()
	defer owner.mu.Unlock()
	if req.GetVersion() != hostgraph.Version || req.GetBrokerId() == 0 {
		return nil, status.Error(codes.FailedPrecondition, "Unsupported host graph binding.")
	}
	dial := owner.hostGraphDial
	if dial == nil && owner.broker != nil {
		dial = owner.broker.Dial
	}
	if dial == nil || owner.HostGraph == nil {
		return nil, status.Error(codes.FailedPrecondition, "Host graph service is unavailable.")
	}
	conn, err := dial(req.GetBrokerId())
	if err != nil {
		return nil, status.Error(codes.Unavailable, "Host graph service is unavailable.")
	}
	if bindErr := owner.HostGraph.Bind(conn); bindErr != nil {
		conn.Close()
		return nil, status.Error(codes.FailedPrecondition, "Host graph service is already bound.")
	}
	return &pb.BindResponse{Version: hostgraph.Version}, nil
}

// callbackBroker is the part of the go-plugin broker that serves a callback: the host opens a server for the plugin to
// dial.
type callbackBroker interface {
	NextId() uint32
	AcceptAndServe(id uint32, newGRPCServer func([]grpc.ServerOption) *grpc.Server)
}

// ServeHostGraph opens the host graph service for this plugin process and binds it: it serves service on a broker
// connection and asks the plugin to dial it. A plugin on an older SDK serves no binding and the bind answers
// Unimplemented: it reads no graph, and the host binds nothing else for it. The context bounds negotiation only. Call
// stop when the process retires: it ends the service, and every watch a plugin holds on it. An uncertain binding
// failure requires retiring the process.
func (c *Client) ServeHostGraph(ctx context.Context, service hostgraph.Service) (func(), error) {
	if c == nil || c.hostGraphClient == nil || c.broker == nil || service == nil {
		return nil, errors.New("host graph broker is unavailable")
	}
	return serveHostGraph(ctx, c.broker, c.hostGraphClient, service)
}

func serveHostGraph(
	ctx context.Context, broker callbackBroker, binding pb.HostGraphBindingClient, service hostgraph.Service,
) (func(), error) {
	var mu sync.Mutex
	var once sync.Once
	var shutdown func()
	stopped := false
	stop := func() {
		once.Do(func() {
			mu.Lock()
			stopped = true
			current := shutdown
			mu.Unlock()
			if current != nil {
				current()
			}
		})
	}
	id := broker.NextId()
	ready := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		broker.AcceptAndServe(id, func(options []grpc.ServerOption) *grpc.Server {
			current := grpc.NewServer(options...)
			retire := hostgraph.RegisterServer(current, service)
			mu.Lock()
			shutdown = func() {
				retire()
				drainHostGraph(current)
			}
			alreadyStopped := stopped
			mu.Unlock()
			if alreadyStopped {
				retire()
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
		return nil, errors.New("host graph callback server could not start")
	case <-ctx.Done():
		stop()
		return nil, ctx.Err()
	}
	response, err := binding.Bind(ctx, &pb.BindRequest{Version: hostgraph.Version, BrokerId: id})
	if err != nil {
		stop()
		return nil, err
	}
	if response.GetVersion() != hostgraph.Version {
		stop()
		return nil, errors.New("unsupported host graph version")
	}
	return stop, nil
}

// Let the final OK status reach readers. A blocked send or an uncooperative RPC must not hold up retirement.
func drainHostGraph(server *grpc.Server) {
	const grace = time.Second
	drained := make(chan struct{})
	go func() {
		server.GracefulStop()
		close(drained)
	}()
	select {
	case <-drained:
	case <-time.After(grace):
		server.Stop()
	}
}
