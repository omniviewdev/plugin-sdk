package lifecycle

import (
	"context"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostgraph"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostgraph/hostgraphtest"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/hostgraph"
)

const hostGraphMethods = "/omniview.hostgraph.v1.HostGraph/"

// call is what a hook of the host saw of one call: the method, and the code of the status it ended with.
type call struct {
	method string
	code   codes.Code
}

// hostHooks are the server options of a host that watches every call. The interceptors see a call before the SDK
// decodes it into its own types and checks it, and the status the call ends with. The stats handler sees every call,
// including one that gRPC refuses before any interceptor runs.
type hostHooks struct {
	mu      sync.Mutex
	unary   []call
	streams []call
	ended   chan call
}

type methodKey struct{}

// options are the host's: a counting interceptor, a bound of its own on the size of a request that it holds a call to
// before the SDK checks it, and a bound on the size of a message that gRPC receives.
func (h *hostHooks) options(receiveBound, requestBound int) []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.ChainUnaryInterceptor(
			func(ctx context.Context, request any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
				response, err := next(ctx, request)
				h.mu.Lock()
				h.unary = append(h.unary, call{info.FullMethod, status.Code(err)})
				h.mu.Unlock()
				return response, err
			},
			func(ctx context.Context, request any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
				if message, ok := request.(proto.Message); ok && proto.Size(message) > requestBound {
					return nil, status.Error(codes.ResourceExhausted, "The call is over the quota of the host.")
				}
				return next(ctx, request)
			},
		),
		grpc.ChainStreamInterceptor(
			func(server any, stream grpc.ServerStream, info *grpc.StreamServerInfo, next grpc.StreamHandler) error {
				err := next(server, stream)
				h.mu.Lock()
				h.streams = append(h.streams, call{info.FullMethod, status.Code(err)})
				h.mu.Unlock()
				return err
			},
		),
		grpc.StatsHandler(h),
		grpc.MaxRecvMsgSize(receiveBound),
	}
}

func (h *hostHooks) TagRPC(ctx context.Context, info *stats.RPCTagInfo) context.Context {
	return context.WithValue(ctx, methodKey{}, info.FullMethodName)
}

func (h *hostHooks) HandleRPC(ctx context.Context, event stats.RPCStats) {
	if end, ok := event.(*stats.End); ok {
		method, _ := ctx.Value(methodKey{}).(string)
		h.ended <- call{method, status.Code(end.Error)}
	}
}

func (*hostHooks) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context { return ctx }

func (*hostHooks) HandleConn(context.Context, stats.ConnStats) {}

// asked counts the reads that reach the service of the host.
type asked struct {
	hostgraph.Service
	reads atomic.Int32
}

func (a *asked) Neighbourhood(
	ctx context.Context, request hostgraph.NeighbourhoodRequest,
) (hostgraph.Neighbourhood, error) {
	a.reads.Add(1)
	return a.Service.Neighbourhood(ctx, request)
}

func (a *asked) Find(ctx context.Context, request hostgraph.FindRequest) (hostgraph.Matches, error) {
	a.reads.Add(1)
	return a.Service.Find(ctx, request)
}

// refusingCredentials are credentials of the host that no connection can use: a server that took them would drop every
// connection of the plugin at the handshake.
type refusingCredentials struct {
	credentials.TransportCredentials // What a server does not call of them.
	handshakes                       atomic.Int32
}

func (c *refusingCredentials) ServerHandshake(net.Conn) (net.Conn, credentials.AuthInfo, error) {
	c.handshakes.Add(1)
	return nil, nil, errors.New("the credentials of the host were used")
}

// blocking is a service that answers a read when the test says so and ignores the context of the call: the handler that
// a server told to wait for its handlers would wait for.
type blocking struct {
	hostgraph.Service
	started chan struct{}
	release chan struct{}
}

func (b *blocking) Info(ctx context.Context, request hostgraph.InfoRequest) (hostgraph.Info, error) {
	close(b.started)
	<-b.release
	return b.Service.Info(ctx, request)
}

// gatedBroker accepts only when the test opens its gate, as a broker that is slow to accept does.
type gatedBroker struct {
	fakeBroker
	gate     chan struct{}
	accepted chan struct{}
}

func (b *gatedBroker) AcceptAndServe(id uint32, newGRPCServer func([]grpc.ServerOption) *grpc.Server) {
	defer close(b.accepted)
	<-b.gate
	b.fakeBroker.AcceptAndServe(id, newGRPCServer)
}

// The broker's options hold the credentials of the connection, which a plugin dials with, and the host does not change.
func TestServeHostGraphKeepsTheCredentialsOfTheBrokerWhateverTheHostAsks(t *testing.T) {
	host := hostgraphtest.New(t, hostgraphtest.Plugin)
	host.Load(hostgraphtest.Standard())
	broker := &fakeBroker{options: []grpc.ServerOption{grpc.Creds(insecure.NewCredentials())}}
	binding := &hostgraph.Binding{}
	plugin := &Server{HostGraph: binding, hostGraphDial: broker.dial}
	hostCredentials := &refusingCredentials{TransportCredentials: insecure.NewCredentials()}
	stop, err := serveHostGraph(
		t.Context(), broker, bindingClient(t, plugin, true), host.Service(), grpc.Creds(hostCredentials),
	)
	require.NoError(t, err)
	t.Cleanup(stop)
	_, err = binding.Info(t.Context(), hostgraph.InfoRequest{Connection: hostgraphtest.Connection})
	require.NoError(t, err, "the credentials of the host replaced those of the broker")
	require.Zero(t, hostCredentials.handshakes.Load())
}

// A stop is bounded: the server does not wait for the handlers of calls that a plugin holds open, whatever the host
// asks of it, or the host would wait for the plugin.
func TestServeHostGraphStopsWithoutWaitingForHandlersWhateverTheHostAsks(t *testing.T) {
	host := hostgraphtest.New(t, hostgraphtest.Plugin)
	host.Load(hostgraphtest.Standard())
	service := &blocking{Service: host.Service(), started: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(func() { close(service.release) })
	broker := &fakeBroker{}
	binding := &hostgraph.Binding{}
	plugin := &Server{HostGraph: binding, hostGraphDial: broker.dial}
	stop, err := serveHostGraph(
		t.Context(), broker, bindingClient(t, plugin, true), service, grpc.WaitForHandlers(true),
	)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ended := make(chan error, 1)
	go func() {
		_, readErr := binding.Info(ctx, hostgraph.InfoRequest{Connection: hostgraphtest.Connection})
		ended <- readErr
	}()
	select {
	case <-service.started:
	case <-ctx.Done():
		t.Fatal("the read did not reach the service")
	}
	stopped := make(chan struct{})
	go func() {
		stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("the stop waited for the handler of a call that the plugin holds open")
	}
	require.Error(t, <-ended, "the call that the stop cut off succeeded")
}

// The host may reuse its slice of options as soon as the call returns, and the broker reads the options when it
// accepts, which can come after: the call keeps a copy. A race detector tells the difference.
func TestServeHostGraphReadsTheOptionsOfTheHostBeforeItReturns(t *testing.T) {
	host := hostgraphtest.New(t, hostgraphtest.Plugin)
	broker := &gatedBroker{gate: make(chan struct{}), accepted: make(chan struct{})}
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // The call ends before the broker accepts.
	options := []grpc.ServerOption{grpc.MaxRecvMsgSize(1 << 10)}
	stop, err := serveHostGraph(ctx, broker, nil, host.Service(), options...)
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, stop)
	close(broker.gate)
	options[0] = grpc.MaxRecvMsgSize(1 << 20)
	<-broker.accepted
}

// The bound that a host is told for the size of a request is the bound of the SDK: a host that receives up to it
// refuses no request that keeps to the other bounds, and the SDK itself refuses what is over it.
func TestServeHostGraphAdmitsTheLargestRequestUnderTheBoundThatTheHostIsTold(t *testing.T) {
	host := hostgraphtest.New(t, hostgraphtest.Plugin)
	host.Load(hostgraphtest.Standard())
	broker := &fakeBroker{}
	binding := &hostgraph.Binding{}
	plugin := &Server{HostGraph: binding, hostGraphDial: broker.dial}
	stop, err := serveHostGraph(
		t.Context(), broker, bindingClient(t, plugin, true), host.Service(), grpc.MaxRecvMsgSize(hostgraph.MaxRequestBytes),
	)
	require.NoError(t, err)
	t.Cleanup(stop)
	conn, err := broker.dial(1)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	raw := pb.NewHostGraphClient(conn)

	// A coverage of as many populations as it may name, each of a type and a scope of the longest texts.
	scope := []resourcev2.ScopeEntry{{Dimension: "d", Value: strings.Repeat("v", hostgraph.MaxText-4)}}
	units := slices.Repeat(
		[]hostgraph.Unit{{Type: strings.Repeat("t", hostgraph.MaxText), Scope: scope}}, hostgraph.MaxCoverageUnits,
	)
	covered, err := binding.Coverage(t.Context(), hostgraph.CoverageRequest{
		Target: hostgraph.Target{Connection: hostgraphtest.Connection}, Units: units,
	})
	require.NoError(t, err)
	require.Len(t, covered.Populations, hostgraph.MaxCoverageUnits)

	// The bound of gRPC and the bound of the SDK are the same: a message of exactly the bound passes the first and
	// is held by the second, and one byte more does not pass the first.
	find := &pb.FindRequest{Target: &pb.Target{Connection: hostgraphtest.Connection}}
	const tagAndLength = 1 + 3 // The field of the prefix: a tag, and a length of three bytes.
	find.Prefix = strings.Repeat("p", hostgraph.MaxRequestBytes-proto.Size(find)-tagAndLength)
	require.Equal(t, hostgraph.MaxRequestBytes, proto.Size(find))
	_, err = raw.Find(t.Context(), find)
	require.Equal(t, codes.InvalidArgument, status.Code(err), "the prefix is too long, and the message is not")
	find.Prefix += "p"
	_, err = raw.Find(t.Context(), find)
	require.Equal(t, codes.ResourceExhausted, status.Code(err))
}

func TestServeHostGraphServesTheServerOptionsOfTheHost(t *testing.T) {
	const receiveBound, requestBound = 1 << 10, 1 << 9
	host := hostgraphtest.New(t, hostgraphtest.Plugin)
	host.Load(hostgraphtest.Standard())
	service := &asked{Service: host.Service()}
	broker := &fakeBroker{options: []grpc.ServerOption{grpc.Creds(insecure.NewCredentials())}}
	binding := &hostgraph.Binding{}
	plugin := &Server{HostGraph: binding, hostGraphDial: broker.dial}
	hooks := &hostHooks{ended: make(chan call, 16)}
	stop, err := serveHostGraph(
		t.Context(), broker, bindingClient(t, plugin, true), service, hooks.options(receiveBound, requestBound)...,
	)
	require.NoError(t, err)
	t.Cleanup(stop)
	const firstBrokerID = 1
	conn, err := broker.dial(firstBrokerID)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	raw := pb.NewHostGraphClient(conn)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	method := func(name string, code codes.Code) call { return call{hostGraphMethods + name, code} }
	// next waits for the stats handler to say that a call has ended: it does so a moment after the client has its answer.
	next := func() call {
		select {
		case ended := <-hooks.ended:
			return ended
		case <-ctx.Done():
			t.Fatal("the stats handler of the host did not see the call end")
			return call{}
		}
	}

	// A read that the SDK accepts.
	_, err = binding.Info(ctx, hostgraph.InfoRequest{Connection: hostgraphtest.Connection})
	require.NoError(t, err)
	require.Equal(t, method("Info", codes.OK), next())

	// A read that the SDK refuses as invalid is a call of the host's interceptor, which sees the status the plugin gets.
	// It is sent past the checks that the client of the SDK makes first, as the plugin's own transport can send it.
	_, err = raw.Neighbourhood(ctx, &pb.NeighbourhoodRequest{
		Target: &pb.Target{Connection: hostgraphtest.Connection}, Down: hostgraph.MaxNeighbourhoodDepth + 1,
	})
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	require.Equal(t, method("Neighbourhood", codes.InvalidArgument), next())

	// A request over the receive bound is refused before any interceptor runs, and never reaches the SDK's checks or
	// the service. The stats handler sees it.
	_, err = raw.Find(ctx, &pb.FindRequest{
		Target: &pb.Target{Connection: hostgraphtest.Connection},
		Type:   "widgets",
		Prefix: strings.Repeat("w", 2*receiveBound),
	})
	require.Equal(t, codes.ResourceExhausted, status.Code(err))
	require.Equal(t, method("Find", codes.ResourceExhausted), next())

	// A request that the SDK accepts, and that is over the bound, is a bound of the read to the plugin.
	labels := func(n int) map[string]string {
		out := make(map[string]string)
		for i := range n {
			out["label"+strconv.Itoa(i)] = strings.Repeat("v", 200)
		}
		return out
	}
	_, err = binding.Find(ctx, hostgraph.FindRequest{
		Target: hostgraph.Target{Connection: hostgraphtest.Connection}, Labels: labels(8),
	})
	require.Equal(t, "RESOURCE_LIMIT", resourcev2.ErrorCode(err))
	require.Equal(t, method("Find", codes.ResourceExhausted), next())

	// An interceptor of the host that holds a call to a bound of its own, ahead of the SDK's checks, refuses it with a
	// status. This request is invalid too, and the plugin is told the host's refusal and not the SDK's. A request of
	// the SDK's client that the host refuses reads as a bound of the read.
	_, err = raw.Neighbourhood(ctx, &pb.NeighbourhoodRequest{
		Target:     &pb.Target{Connection: hostgraphtest.Connection},
		Down:       hostgraph.MaxNeighbourhoodDepth + 1,
		Attributes: slices.Repeat([]string{strings.Repeat("a", 100)}, 6),
	})
	require.Equal(t, codes.ResourceExhausted, status.Code(err))
	require.Equal(t, method("Neighbourhood", codes.ResourceExhausted), next())
	_, err = binding.Find(ctx, hostgraph.FindRequest{
		Target: hostgraph.Target{Connection: hostgraphtest.Connection}, Labels: labels(4),
	})
	require.Equal(t, "RESOURCE_LIMIT", resourcev2.ErrorCode(err))
	require.Equal(t, method("Find", codes.ResourceExhausted), next())
	require.Zero(t, service.reads.Load(), "a call that was refused reached the service of the host")

	// A watch is a call of the stream interceptor: refused by the SDK as invalid, or by gRPC as over the receive bound
	// (the handler reads the request of a stream after the interceptor starts), or ended by the plugin.
	refused, err := raw.Watch(ctx, &pb.WatchRequest{Connections: []*pb.WatchConnection{{Connection: ""}}})
	require.NoError(t, err)
	_, err = refused.Recv()
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	require.Equal(t, method("Watch", codes.InvalidArgument), next())
	oversized, err := raw.Watch(ctx, &pb.WatchRequest{Cursor: strings.Repeat("c", 2*receiveBound)})
	require.NoError(t, err)
	_, err = oversized.Recv()
	require.Equal(t, codes.ResourceExhausted, status.Code(err))
	require.Equal(t, method("Watch", codes.ResourceExhausted), next())
	watch, err := binding.Watch(ctx, hostgraph.WatchRequest{})
	require.NoError(t, err)
	require.NoError(t, watch.Close())
	require.Equal(t, method("Watch", codes.Canceled), next())

	hooks.mu.Lock()
	defer hooks.mu.Unlock()
	require.Equal(
		t, []call{
			method("Info", codes.OK),
			method("Neighbourhood", codes.InvalidArgument),
			method("Neighbourhood", codes.ResourceExhausted),
			method("Find", codes.ResourceExhausted),
		}, hooks.unary,
		"an interceptor sees the calls that gRPC hands on, the SDK's refusal of one and its own",
	)
	require.Equal(
		t, []call{
			method("Watch", codes.InvalidArgument), method("Watch", codes.ResourceExhausted), method("Watch", codes.Canceled),
		}, hooks.streams,
	)
}
