package signalsplugin_test

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalsplugin "github.com/omniviewdev/plugin-sdk/pkg/signals/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// wirePlugin is a peer that answers with the messages it is given, whatever the SDK's server would refuse to send, and
// keeps the queries that reach it.
type wirePlugin struct {
	signalspb.SignalsPluginServer
	catalog signals.Catalog
	// entered and release, when not nil, hold one Describe: it says that it is in, and answers when released.
	entered, release chan struct{}
	hold             atomic.Bool

	mu    sync.Mutex
	asked []*signalspb.QueryRequest
}

func (p *wirePlugin) Describe(context.Context, *signalspb.DescribeRequest) (*signalspb.Catalog, error) {
	if p.hold.CompareAndSwap(true, false) {
		p.entered <- struct{}{}
		<-p.release
	}
	return p.catalog.ToProto(), nil
}

func (p *wirePlugin) Query(_ context.Context, m *signalspb.QueryRequest) (*signalspb.QueryResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked = append(p.asked, m)
	return &signalspb.QueryResponse{}, nil
}

func (p *wirePlugin) queries() []*signalspb.QueryRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.asked
}

func servePlugin(t *testing.T, p *wirePlugin) *grpc.ClientConn {
	t.Helper()
	return serve(t, func(s *grpc.Server) { signalspb.RegisterSignalsPluginServer(s, p) })
}

func evaluating() signals.Catalog {
	source := signals.Source{PluginID: testPlugin, ProviderID: testPlugin, DatasourceUID: "d1"}
	return signals.Catalog{Epoch: "e1", Evaluators: []signals.Evaluator{{Name: "promql", Source: source}}}
}

// evaluation is a query of a recipe, in cores, by the datasource "d1".
func evaluation() signals.QueryRequest {
	r := validRequest()
	r.Recipes = []signals.Recipe{{ID: r.Signals[0], Evaluator: "promql", Expression: "up", Unit: unit.Cores}}
	r.Datasource = "d1"
	return r
}

func TestARefusedCatalogSaysNothingOfAnEvaluator(t *testing.T) {
	catalog := evaluating()
	catalog.Evaluators = append(catalog.Evaluators, catalog.Evaluators[0])
	peer := &wirePlugin{catalog: catalog}
	client := signalsplugin.NewClient(servePlugin(t, peer))

	for range 2 {
		_, err := client.Query(t.Context(), evaluation())
		require.Equal(t, codes.Internal, status.Code(err))
	}
	require.Empty(t, peer.queries())
}

func TestARecipeCarriesItsUnitOnlyToAPluginThatEvaluates(t *testing.T) {
	for name, tc := range map[string]struct {
		catalog signals.Catalog
		unit    string
	}{"evaluates": {evaluating(), "cores"}, "does not": {signals.Catalog{Epoch: "e1"}, ""}} {
		peer := &wirePlugin{catalog: tc.catalog}
		request := evaluation()
		request.Datasource = ""

		_, err := signalsplugin.NewClient(servePlugin(t, peer)).Query(t.Context(), request)

		require.NoError(t, err, name)
		require.Len(t, peer.queries(), 1, name)
		require.Equal(t, tc.unit, peer.queries()[0].GetRecipes()[0].GetUnit(), name)
		require.Equal(t, unit.Cores, request.Recipes[0].Unit, "the request of the caller is not changed")
	}
}

// A plugin that is installed may have a recipe under another name than its signal: it keeps the signal, and the host is
// given no recipe that it would send to another plugin. A publisher that is built with this SDK is refused.
func TestOnlyTheRecipeOfAnInstalledPluginIsDropped(t *testing.T) {
	catalog := validCatalog()
	catalog.Descriptors[0].Recipe = &signals.Recipe{ID: "rate", Evaluator: "promql", Expression: "up"}

	installed := signalsplugin.NewClient(servePlugin(t, &wirePlugin{catalog: catalog}))
	got, err := installed.Describe(t.Context(), validDescribe())
	require.NoError(t, err)
	require.Len(t, got.Descriptors, 1)
	require.Nil(t, got.Descriptors[0].Recipe)

	provider := &fake{t: t, describe: func(context.Context, signals.DescribeRequest) (signals.Catalog, error) {
		return catalog, nil
	}}
	built := signalsplugin.NewClient(serve(t, func(s *grpc.Server) { signalsplugin.RegisterServer(s, provider) }))
	_, err = built.Describe(t.Context(), validDescribe())
	require.Equal(t, codes.Internal, status.Code(err))
}

// replaced is a connection that reaches one peer and then, once it has lost it, another.
type replaced struct {
	conn        *grpc.ClientConn
	first, next *grpc.Server
	target      atomic.Pointer[bufconn.Listener]
}

func replaceable(t *testing.T, first, next *wirePlugin) *replaced {
	t.Helper()
	r := &replaced{}
	listen := func(p *wirePlugin) (*grpc.Server, *bufconn.Listener) {
		server, listener := grpc.NewServer(), bufconn.Listen(1<<20)
		signalspb.RegisterSignalsPluginServer(server, p)
		go func() { _ = server.Serve(listener) }()
		t.Cleanup(server.Stop)
		return server, listener
	}
	var one, two *bufconn.Listener
	r.first, one = listen(first)
	r.next, two = listen(next)
	r.target.Store(one)
	conn, err := grpc.NewClient("passthrough:///signals", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
			listener := r.target.Load()
			if listener == one {
				defer r.target.CompareAndSwap(one, two)
			}
			return listener.Dial()
		}))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	r.conn = conn
	return r
}

func (r *replaced) lost(t *testing.T) {
	t.Helper()
	require.True(t, r.conn.WaitForStateChange(t.Context(), connectivity.Ready))
}

func TestWhatAPeerSaidIsNotSaidOfTheNext(t *testing.T) {
	first, next := &wirePlugin{catalog: evaluating()}, &wirePlugin{catalog: signals.Catalog{Epoch: "e2"}}
	r := replaceable(t, first, next)
	client := signalsplugin.NewClient(r.conn)
	_, err := client.Query(t.Context(), evaluation())
	require.NoError(t, err)

	r.first.Stop()
	r.lost(t)

	_, err = client.Query(t.Context(), evaluation())
	require.Equal(t, codes.Unimplemented, status.Code(err))
	require.Empty(t, next.queries())
}

func TestALateCatalogOfThePeerThatWasLostSaysNothing(t *testing.T) {
	first := &wirePlugin{catalog: evaluating(), entered: make(chan struct{}), release: make(chan struct{})}
	next := &wirePlugin{catalog: signals.Catalog{Epoch: "e2"}}
	r := replaceable(t, first, next)
	client := signalsplugin.NewClient(r.conn)
	_, err := client.Describe(t.Context(), validDescribe())
	require.NoError(t, err)

	first.hold.Store(true)
	late := make(chan error, 1)
	go func() {
		_, described := client.Describe(context.WithoutCancel(t.Context()), validDescribe())
		late <- described
	}()
	<-first.entered
	stopped := make(chan struct{})
	go func() { r.first.GracefulStop(); close(stopped) }()
	r.lost(t)
	_, err = client.Query(t.Context(), evaluation())
	require.Equal(t, codes.Unimplemented, status.Code(err))

	close(first.release)
	require.NoError(t, <-late, "the call that was in flight is answered")
	<-stopped

	_, err = client.Query(t.Context(), evaluation())
	require.Equal(t, codes.Unimplemented, status.Code(err))
	require.Empty(t, next.queries())
}
