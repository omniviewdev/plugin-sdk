package lifecycle

import (
	"context"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostgraph"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostgraph/hostgraphtest"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/hostgraph"
)

const hostGraphBufferBytes = 1 << 20

// fakeBroker is the part of the go-plugin broker that a callback needs, over bufconn: the host opens a server, and the
// plugin dials it by its id.
type fakeBroker struct {
	mu        sync.Mutex
	last      uint32
	listeners map[uint32]*bufconn.Listener
	// options are what the broker gives the server it asks the host for, as go-plugin gives the credentials of a
	// connection that it secures.
	options []grpc.ServerOption
}

func (b *fakeBroker) NextId() uint32 { //nolint:revive // The name is the go-plugin broker's.
	b.mu.Lock()
	defer b.mu.Unlock()
	b.last++
	return b.last
}

func (b *fakeBroker) AcceptAndServe(id uint32, newGRPCServer func([]grpc.ServerOption) *grpc.Server) {
	listener := bufconn.Listen(hostGraphBufferBytes)
	b.mu.Lock()
	if b.listeners == nil {
		b.listeners = make(map[uint32]*bufconn.Listener)
	}
	b.listeners[id] = listener
	b.mu.Unlock()
	_ = newGRPCServer(b.options).Serve(listener)
}

func (b *fakeBroker) dial(id uint32) (*grpc.ClientConn, error) {
	b.mu.Lock()
	listener := b.listeners[id]
	b.mu.Unlock()
	conn, err := dialBuffer(listener)
	if err == nil {
		conn.Connect() // As go-plugin's broker, which dials at once.
	}
	return conn, err
}

func dialBuffer(listener *bufconn.Listener) (*grpc.ClientConn, error) {
	return grpc.NewClient("passthrough:///hostgraph",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }),
	)
}

// bindingClient serves a plugin's binding service over bufconn, and returns the host's client of it.
func bindingClient(t *testing.T, owner *Server, register bool) pb.HostGraphBindingClient {
	t.Helper()
	listener := bufconn.Listen(hostGraphBufferBytes)
	server := grpc.NewServer()
	if register {
		pb.RegisterHostGraphBindingServer(server, &hostGraphBindingServer{owner: owner})
	}
	go func() { _ = server.Serve(listener) }()
	conn, err := dialBuffer(listener)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = conn.Close()
		server.Stop()
	})
	return pb.NewHostGraphBindingClient(conn)
}

func TestHostGraphNegotiationRejectsUnsupportedAndUnavailableBindings(t *testing.T) {
	server := &hostGraphBindingServer{owner: &Server{HostGraph: &hostgraph.Binding{}}}
	for name, request := range map[string]*pb.BindRequest{
		"a version this SDK does not speak": {Version: contract.HostGraphWire + 1, BrokerId: 1},
		"no broker id":                      {Version: contract.HostGraphWire},
		"no way to dial the broker":         {Version: contract.HostGraphWire, BrokerId: 1},
	} {
		_, err := server.Bind(context.Background(), request)
		require.Equal(t, codes.FailedPrecondition, status.Code(err), name)
	}
	unbound := &hostGraphBindingServer{owner: &Server{}}
	_, err := unbound.Bind(context.Background(), &pb.BindRequest{Version: contract.HostGraphWire, BrokerId: 1})
	require.Equal(t, codes.FailedPrecondition, status.Code(err), "a process with no host graph binding accepted one")

	lost := &hostGraphBindingServer{owner: &Server{
		HostGraph:     &hostgraph.Binding{},
		hostGraphDial: func(uint32) (*grpc.ClientConn, error) { return nil, net.ErrClosed },
	}}
	_, err = lost.Bind(context.Background(), &pb.BindRequest{Version: contract.HostGraphWire, BrokerId: 1})
	require.Equal(t, codes.Unavailable, status.Code(err))
}

func TestHostGraphBindsOnceAndTheBindingReads(t *testing.T) {
	host := hostgraphtest.New(t, hostgraphtest.Plugin)
	host.Load(hostgraphtest.Standard())
	binding := &hostgraph.Binding{}
	const brokerID = 7
	server := &hostGraphBindingServer{owner: &Server{
		HostGraph: binding,
		hostGraphDial: func(id uint32) (*grpc.ClientConn, error) {
			require.EqualValues(t, brokerID, id)
			return host.Conn(), nil
		},
	}}

	response, err := server.Bind(context.Background(),
		&pb.BindRequest{Version: contract.HostGraphWire, BrokerId: brokerID})
	require.NoError(t, err)
	require.Equal(t, contract.HostGraphWire, response.GetVersion())
	info, err := binding.Info(context.Background(), hostgraph.InfoRequest{Connection: hostgraphtest.Connection})
	require.NoError(t, err)
	require.True(t, info.Available)

	_, err = server.Bind(context.Background(), &pb.BindRequest{Version: contract.HostGraphWire, BrokerId: brokerID})
	require.Equal(t, codes.FailedPrecondition, status.Code(err), "a second binding was accepted")
}

func TestServeHostGraphBindsTheProcessAndStopsWithIt(t *testing.T) {
	host := hostgraphtest.New(t, hostgraphtest.Plugin)
	host.Load(hostgraphtest.Standard())
	broker := &fakeBroker{}
	binding := &hostgraph.Binding{}
	plugin := &Server{HostGraph: binding, hostGraphDial: broker.dial}

	stop, err := serveHostGraph(context.Background(), broker, bindingClient(t, plugin, true), host.Service())
	require.NoError(t, err)
	require.NotNil(t, stop)
	info, err := binding.Info(context.Background(), hostgraph.InfoRequest{Connection: hostgraphtest.Connection})
	require.NoError(t, err)
	require.True(t, info.Available)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stream, err := binding.Watch(ctx, hostgraph.WatchRequest{})
	require.NoError(t, err)
	defer stream.Close()
	receiving := make(chan struct{})
	ended := make(chan error, 1)
	go func() {
		close(receiving)
		_, recvErr := stream.Recv()
		ended <- recvErr
	}()
	<-receiving
	stop()
	stop()
	require.ErrorIs(t, <-ended, io.EOF)
	_, err = binding.Info(ctx, hostgraph.InfoRequest{Connection: hostgraphtest.Connection})
	require.Equal(t, "UNAVAILABLE", resourcev2.ErrorCode(err), "the host's service outlived its process")
}

func TestServeHostGraphReportsAPluginThatServesNoBinding(t *testing.T) {
	stop, err := serveHostGraph(context.Background(), &fakeBroker{}, bindingClient(t, &Server{}, false), nil)
	require.Equal(t, codes.Unimplemented, status.Code(err))
	require.Nil(t, stop)
}

func TestServeHostGraphNeedsAnInitializedClient(t *testing.T) {
	var uninitialized *Client
	stop, err := uninitialized.ServeHostGraph(context.Background(), &hostgraph.Binding{})
	require.Error(t, err)
	require.Nil(t, stop)
	stop, err = (&Client{}).ServeHostGraph(context.Background(), &hostgraph.Binding{})
	require.Error(t, err)
	require.Nil(t, stop)
}
