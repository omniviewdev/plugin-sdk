package hostgraph_test

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostgraph"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostgraph/hostgraphtest"
)

const bufferBytes = 1 << 20

func widget(host *hostgraphtest.Host) hostgraph.Target {
	reference := host.Reference(hostgraphtest.Ref{Connection: hostgraphtest.Connection, Type: "widgets", Name: "w1"})
	return hostgraph.Target{Connection: hostgraphtest.Connection, Reference: &reference}
}

func codeOf(err error) string { return resourcev2.ErrorCode(err) }

// A plugin's test reads a neighbourhood and watches a change, over gRPC and without a host.
func TestAPluginReadsItsNeighbourhoodAndWatchesAChange(t *testing.T) {
	host := hostgraphtest.New(t, hostgraphtest.Plugin)
	host.Load(hostgraphtest.Standard())
	graph := host.Client()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	around, err := graph.Neighbourhood(ctx, hostgraph.NeighbourhoodRequest{Target: widget(host), Down: 1})
	require.NoError(t, err)
	require.Len(t, around.Nodes, 2)
	require.Equal(t, "w1", around.Nodes[0].Resource.Reference.Address.ID)
	require.Equal(t, "g1", around.Nodes[1].Resource.Reference.Address.ID)
	require.Equal(t, 1, around.Nodes[1].Depth)
	require.Equal(t, "owns", around.Edges[0].Type)

	stream, err := graph.Watch(ctx, hostgraph.WatchRequest{
		Connections: []hostgraph.WatchConnection{{Connection: hostgraphtest.Connection}},
	})
	require.NoError(t, err)
	defer stream.Close()

	host.Put(hostgraphtest.Resource{
		Ref: hostgraphtest.Ref{
			Connection: hostgraphtest.Connection,
			Type:       "widgets",
			Name:       "w2",
		}, Facts: map[string]any{"size": 9},
	})
	committed := host.Commit()

	delta, err := stream.Recv()
	require.NoError(t, err)
	require.Len(t, delta.Nodes, 1)
	require.Equal(t, hostgraph.ChangeModified, delta.Nodes[0].Kind)
	require.Equal(t, "w2", delta.Nodes[0].Resource.Reference.Address.ID)
	require.True(t, delta.Nodes[0].At.Equal(committed))
	require.NotEmpty(t, delta.Cursor)

	cancel()
	_, err = stream.Recv()
	require.ErrorIs(t, err, context.Canceled)
}

func TestAHandleNamesTheResourceItWasGivenFor(t *testing.T) {
	host := hostgraphtest.New(t, hostgraphtest.Plugin)
	host.Load(hostgraphtest.Standard())
	graph := host.Client()

	first, err := graph.Neighbourhood(
		context.Background(),
		hostgraph.NeighbourhoodRequest{Target: widget(host), Down: 1},
	)
	require.NoError(t, err)
	second, err := graph.Neighbourhood(
		context.Background(),
		hostgraph.NeighbourhoodRequest{Target: widget(host), Down: 1},
	)
	require.NoError(t, err)
	require.NotEqual(
		t,
		first.Nodes[1].Resource.Handle,
		second.Nodes[1].Resource.Handle,
		"two answers gave one handle for one resource",
	)

	again, err := graph.Neighbourhood(context.Background(), hostgraph.NeighbourhoodRequest{
		Target: hostgraph.Target{Handle: first.Nodes[1].Resource.Handle},
	})
	require.NoError(t, err)
	require.Equal(t, first.Nodes[1].Resource.AddressKey, again.Nodes[0].Resource.AddressKey)

	_, err = graph.Neighbourhood(context.Background(), hostgraph.NeighbourhoodRequest{
		Target: hostgraph.Target{Handle: "forged"},
	})
	require.Equal(t, "NOT_FOUND", codeOf(err))
}

func TestAWatchEndsWithItsContextItsCloseAndItsProcess(t *testing.T) {
	host := hostgraphtest.New(t, hostgraphtest.Plugin)
	host.Load(hostgraphtest.Standard())
	graph := host.Client()
	request := hostgraph.WatchRequest{Root: &hostgraph.WatchRoot{Target: widget(host), Down: 1}}

	closed, err := graph.Watch(context.Background(), request)
	require.NoError(t, err)
	require.NoError(t, closed.Close())
	_, err = closed.Recv()
	require.ErrorIs(t, err, context.Canceled)

	held, err := graph.Watch(context.Background(), request)
	require.NoError(t, err)
	host.Reset(hostgraph.ResetExpired)
	delta, err := held.Recv()
	require.NoError(t, err)
	require.NotNil(t, delta.Reset)
	require.Equal(t, hostgraph.ResetExpired, delta.Reset.Cause)
	require.Equal(t, hostgraphtest.Connection, delta.Reset.Connections[0].Connection)

	host.Retire()
	_, err = held.Recv()
	require.ErrorIs(t, err, io.EOF)
	_, err = graph.Watch(context.Background(), request)
	require.Equal(t, "UNAVAILABLE", codeOf(err))
}

func TestAPluginReadsNothingOfAnotherPlugin(t *testing.T) {
	host := hostgraphtest.New(t, hostgraphtest.Plugin)
	host.Load(hostgraphtest.Standard())
	graph := host.Client()
	other := widget(host)
	other.PluginID = "another"
	elsewhere := widget(host)
	elsewhere.Connection = "staging"

	for name, target := range map[string]hostgraph.Target{"another plugin": other, "another connection": elsewhere} {
		_, err := graph.Neighbourhood(context.Background(), hostgraph.NeighbourhoodRequest{Target: target})
		require.Equal(t, "FORBIDDEN", codeOf(err), name)
		_, err = graph.Watch(context.Background(), hostgraph.WatchRequest{Root: &hostgraph.WatchRoot{Target: target}})
		require.Equal(t, "FORBIDDEN", codeOf(err), name+": a watch that is refused says so when it is taken")
	}
	_, err := graph.Catalog(
		context.Background(),
		hostgraph.CatalogRequest{Target: hostgraph.Target{PluginID: "another"}},
	)
	require.Equal(t, "FORBIDDEN", codeOf(err))
}

func TestARequestOutsideTheBoundsNeverLeavesThePlugin(t *testing.T) {
	var asked bool
	graph := serve(t, &stub{neighbourhood: func(hostgraph.NeighbourhoodRequest) (hostgraph.Neighbourhood, error) {
		asked = true
		return hostgraph.Neighbourhood{}, nil
	}})
	_, err := graph.Neighbourhood(context.Background(), hostgraph.NeighbourhoodRequest{
		Target: hostgraph.Target{Connection: "c"}, Down: hostgraph.MaxNeighbourhoodDepth + 1,
	})
	require.Equal(t, "INVALID_REQUEST", codeOf(err))
	require.False(t, asked)
}

func TestAnAnswerThatBreaksTheContractIsTheHostsFault(t *testing.T) {
	reference := resourcev2.ResourceReference{
		Address: resourcev2.ResourceAddress{Provider: "p", Authority: "c", Type: "t", ID: "i"},
	}
	graph := serve(t, &stub{neighbourhood: func(hostgraph.NeighbourhoodRequest) (hostgraph.Neighbourhood, error) {
		return hostgraph.Neighbourhood{
			Nodes: []hostgraph.Node{
				{Resource: hostgraph.Resource{Connection: "c", Reference: &reference}, State: hostgraph.NodeLive},
			},
			Edges: []hostgraph.Edge{
				{Source: 0, Target: 3, Sense: hostgraph.SenseForward, Origin: hostgraph.OriginStored},
			},
		}, nil
	}})
	_, err := graph.Neighbourhood(context.Background(), hostgraph.NeighbourhoodRequest{
		Target: hostgraph.Target{Connection: "c", Reference: &reference},
	})
	require.Equal(t, "INTERNAL", codeOf(err))
}

func TestWhatTheHostDoesNotClassifyNeverReachesThePlugin(t *testing.T) {
	graph := serve(t, &stub{neighbourhood: func(hostgraph.NeighbourhoodRequest) (hostgraph.Neighbourhood, error) {
		return hostgraph.Neighbourhood{}, errors.New("token=hunter2 at /var/secret")
	}})
	reference := resourcev2.ResourceReference{
		Address: resourcev2.ResourceAddress{Provider: "p", Authority: "c", Type: "t", ID: "i"},
	}
	_, err := graph.Neighbourhood(
		context.Background(),
		hostgraph.NeighbourhoodRequest{Target: hostgraph.Target{Connection: "c", Reference: &reference}},
	)
	require.Equal(t, "INTERNAL", codeOf(err))
	require.NotContains(t, err.Error(), "hunter2")

	var typed *resourcev2.ResourceOperationError
	graph = serve(t, &stub{neighbourhood: func(hostgraph.NeighbourhoodRequest) (hostgraph.Neighbourhood, error) {
		return hostgraph.Neighbourhood{}, resourcev2.NewError(
			"RESOURCE_LIMIT",
			"The neighbourhood is too large to read from here.",
		)
	}})
	_, err = graph.Neighbourhood(
		context.Background(),
		hostgraph.NeighbourhoodRequest{Target: hostgraph.Target{Connection: "c", Reference: &reference}},
	)
	require.ErrorAs(t, err, &typed)
	require.Equal(t, "RESOURCE_LIMIT", typed.Code)
	require.Equal(t, "The neighbourhood is too large to read from here.", typed.Message)
}

func TestTheBindingIsUnavailableBeforeTheHostBindsAndAfterItCloses(t *testing.T) {
	host := hostgraphtest.New(t, hostgraphtest.Plugin)
	host.Load(hostgraphtest.Standard())
	var binding hostgraph.Binding
	ask := func() error {
		_, err := binding.Info(context.Background(), hostgraph.InfoRequest{Connection: hostgraphtest.Connection})
		return err
	}
	require.ErrorIs(t, ask(), hostgraph.ErrUnavailable)
	_, err := binding.Watch(context.Background(), hostgraph.WatchRequest{})
	require.ErrorIs(t, err, hostgraph.ErrUnavailable)
	require.False(t, binding.Bound())

	require.ErrorIs(t, binding.Bind(nil), hostgraph.ErrUnavailable)
	require.NoError(t, binding.Bind(host.Conn()))
	require.True(t, binding.Bound())
	require.NoError(t, ask())
	require.ErrorIs(t, binding.Bind(host.Conn()), hostgraph.ErrUnavailable, "a second binding was accepted")

	_ = binding.Close()
	require.ErrorIs(t, ask(), hostgraph.ErrUnavailable)
	require.ErrorIs(t, binding.Bind(host.Conn()), hostgraph.ErrUnavailable, "a closed binding was bound again")
}

// stub is a host service that answers one read, and refuses the rest.
type stub struct {
	hostgraph.Service
	neighbourhood func(hostgraph.NeighbourhoodRequest) (hostgraph.Neighbourhood, error)
}

func (s *stub) Neighbourhood(
	_ context.Context,
	request hostgraph.NeighbourhoodRequest,
) (hostgraph.Neighbourhood, error) {
	return s.neighbourhood(request)
}

func serve(t *testing.T, service hostgraph.Service) *hostgraph.Client {
	t.Helper()
	listener := bufconn.Listen(bufferBytes)
	server := grpc.NewServer()
	hostgraph.RegisterServer(server, service)
	go func() { _ = server.Serve(listener) }()
	conn, err := grpc.NewClient("passthrough:///stub",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }),
	)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = conn.Close()
		server.Stop()
	})
	return hostgraph.NewClient(conn)
}
