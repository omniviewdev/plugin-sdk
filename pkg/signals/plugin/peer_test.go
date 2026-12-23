package signalsplugin_test

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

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

	mu         sync.Mutex
	asked      []*signalspb.QueryRequest
	configured []*signalspb.ConfigureRequest
}

func (p *wirePlugin) Configure(_ context.Context, m *signalspb.ConfigureRequest) (*signalspb.ConfigureResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.configured = append(p.configured, m)
	return nil, status.Error(codes.Unavailable, "")
}

func (p *wirePlugin) Describe(context.Context, *signalspb.DescribeRequest) (*signalspb.Catalog, error) {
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
	require.True(t, got.Descriptors[0].RecipeDropped, "the host can tell it from a signal of its plugin")
	native, err := signalsplugin.NewClient(servePlugin(t, &wirePlugin{catalog: validCatalog()})).
		Describe(t.Context(), validDescribe())
	require.NoError(t, err)
	require.False(t, native.Descriptors[0].RecipeDropped)

	provider := &fake{t: t, describe: func(context.Context, signals.DescribeRequest) (signals.Catalog, error) {
		return catalog, nil
	}}
	built := signalsplugin.NewClient(serve(t, func(s *grpc.Server) { signalsplugin.RegisterServer(s, provider) }))
	_, err = built.Describe(t.Context(), validDescribe())
	require.Equal(t, codes.Internal, status.Code(err))
}

func TestAPreviewCarriesTheUnitOfItsRecipeOnlyToAPluginThatEvaluates(t *testing.T) {
	served := evaluating()
	served.Configure = true
	for name, tc := range map[string]struct {
		catalog signals.Catalog
		unit    string
	}{"evaluates": {served, "cores"}, "does not": {signals.Catalog{Epoch: "e1", Configure: true}, ""}} {
		peer := &wirePlugin{catalog: tc.catalog}
		recipe := evaluation().Recipes[0]
		request := signals.ConfigureRequest{
			Connection: "prod", Deadline: time.Second,
			Preview: &signals.PreviewRequest{
				Datasource: "d1", Recipe: recipe, Subject: validRequest().Subjects[0],
				Window: signals.ReadWindow{Current: &signals.CurrentRead{At: testStart}},
			},
		}

		_, err := signalsplugin.NewClient(servePlugin(t, peer)).Configure(t.Context(), request)

		require.Equal(t, codes.Unavailable, status.Code(err), name)
		require.Len(t, peer.configured, 1, name)
		require.Equal(t, tc.unit, peer.configured[0].GetPreview().GetRecipe().GetUnit(), name)
		require.Equal(t, unit.Cores, request.Preview.Recipe.Unit, "the request of the caller is not changed")
	}
}

// A client of this SDK sends no recipe that is not of a signal that it asks for, whatever a server still takes.
func TestAClientSendsOnlyRecipesOfItsSignals(t *testing.T) {
	peer := &wirePlugin{catalog: evaluating()}
	request := validRequest()
	request.Recipes = []signals.Recipe{{ID: "rate", Evaluator: "promql", Expression: "up"}}

	_, err := signalsplugin.NewClient(servePlugin(t, peer)).Query(t.Context(), request)

	require.Equal(t, codes.InvalidArgument, status.Code(err))
	require.Empty(t, peer.queries())
}

// A host from before the datasource and the units sends what the golden files of revision 3 hold.
func TestTheServerTakesAQueryOfRevision3(t *testing.T) {
	var asked []signals.QueryRequest
	provider := &fake{t: t, query: func(_ context.Context, r signals.QueryRequest) (signals.QueryResponse, error) {
		asked = append(asked, r)
		return signals.QueryResponse{}, nil
	}}
	wire := signalspb.NewSignalsPluginClient(serve(t, func(s *grpc.Server) { signalsplugin.RegisterServer(s, provider) }))
	for _, name := range []string{"query-current", "query-range", "query-rows"} {
		raw, err := os.ReadFile("../testdata/revision3/" + name + ".pb")
		require.NoError(t, err)
		var message signalspb.QueryRequest
		require.NoError(t, proto.Unmarshal(raw, &message))

		_, err = wire.Query(t.Context(), &message)

		require.NoError(t, err, name)
	}
	require.Len(t, asked, 3)
}
