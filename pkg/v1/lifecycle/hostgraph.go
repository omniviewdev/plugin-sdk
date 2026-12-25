package lifecycle

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/internal/brokerbind"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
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
	if req.GetVersion() != contract.HostGraphWire || req.GetBrokerId() == 0 {
		return nil, status.Error(codes.FailedPrecondition, "Unsupported host graph binding.")
	}
	dial := owner.hostGraphDial
	if dial == nil && owner.broker != nil {
		dial = func(id uint32) (*grpc.ClientConn, error) { return dialHost(owner.broker, id) }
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
	return &pb.BindResponse{Version: contract.HostGraphWire}, nil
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
//
// The options are the host's own options for the gRPC server that carries the service: interceptors that audit and
// charge every call, the largest message the server receives ([hostgraph.MaxRequestBytes] admits every request of a
// plugin), a stats handler. The options that the broker gives the server (the credentials of the connection), and the
// SDK's own (a stop does not wait for the handlers of calls that a plugin holds open), follow them and win a conflict:
// the credentials and the way the server stops are not the host's to change. The SDK decodes a request into its own
// types, and holds it to the bounds of the package, after the interceptors run; an interceptor sees the status the
// call returns, a refusal by the SDK of an invalid request included. A unary request over the receive bound is
// refused by gRPC before any interceptor runs, so a host that counts those calls too reads them from a stats handler;
// a stream interceptor does see a watch whose request is over it, as the status the call ends with. The call keeps
// its own copy of the options.
//
// The context must have a deadline: the bind waits for any other bind of the process, and for the plugin's connection.
func (c *Client) ServeHostGraph(
	ctx context.Context, service hostgraph.Service, options ...grpc.ServerOption,
) (func(), error) {
	if c == nil || c.hostGraphClient == nil || c.broker == nil || service == nil {
		return nil, errors.New("host graph broker is unavailable")
	}
	return serveHostGraph(ctx, c.broker, c.hostGraphClient, service, options...)
}

// serverOptions orders the options of the server: the host's first, then what the SDK depends on, so that it wins. The
// broker's options are the credentials of the connection, which the plugin dials with. A stop must not wait for the
// handlers of calls that the plugin holds open, or a host that retires a process would wait for it.
func serverOptions(host, broker []grpc.ServerOption) []grpc.ServerOption {
	return slices.Concat(host, broker, []grpc.ServerOption{grpc.WaitForHandlers(false)})
}

func serveHostGraph(
	ctx context.Context, broker callbackBroker, binding pb.HostGraphBindingClient, service hostgraph.Service,
	options ...grpc.ServerOption,
) (func(), error) {
	// The broker reads the options when it accepts, which can come after this call returns: the host may have reused
	// its slice by then.
	options = slices.Clone(options)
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
	release, err := brokerbind.Lock(ctx, broker)
	if err != nil {
		return nil, err
	}
	defer release()
	connected := newArrival()
	id := broker.NextId()
	ready := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		broker.AcceptAndServe(id, func(brokerOptions []grpc.ServerOption) *grpc.Server {
			current := grpc.NewServer(append(serverOptions(options, brokerOptions), grpc.StatsHandler(connected))...)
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
	response, err := binding.Bind(ctx, &pb.BindRequest{Version: contract.HostGraphWire, BrokerId: id})
	if err != nil {
		stop()
		return nil, err
	}
	if response.GetVersion() != contract.HostGraphWire {
		stop()
		return nil, errors.New("unsupported host graph version")
	}
	if err = connected.wait(ctx, done); err != nil {
		stop()
		return nil, err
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
