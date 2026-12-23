package signalsplugin_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalsplugin "github.com/omniviewdev/plugin-sdk/pkg/signals/plugin"
)

// A datasource is a member that a plugin built before the contract does not read: it would answer from whatever it
// has. It is sent only to a plugin whose catalog listed an evaluator.
func TestADatasourceIsSentOnlyToAPluginThatEvaluates(t *testing.T) {
	var asked []string
	evaluators := []signals.Evaluator(nil)
	provider := &fake{t: t}
	provider.describe = func(context.Context, signals.DescribeRequest) (signals.Catalog, error) {
		return signals.Catalog{Epoch: "e1", Evaluators: evaluators}, nil
	}
	provider.query = func(_ context.Context, r signals.QueryRequest) (signals.QueryResponse, error) {
		asked = append(asked, r.Datasource)
		return signals.QueryResponse{}, nil
	}
	client := func() *signalsplugin.Client {
		return signalsplugin.NewClient(serve(t, func(s *grpc.Server) { signalsplugin.RegisterServer(s, provider) }))
	}
	named := validRequest()
	named.Recipes = []signals.Recipe{{ID: named.Signals[0], Evaluator: "promql", Expression: "up"}}
	named.Datasource = "d1"

	_, err := client().Query(t.Context(), named)
	require.Equal(t, codes.Unimplemented, status.Code(err), "no catalog of the plugin lists an evaluator")
	require.Empty(t, asked)
	_, err = client().Query(t.Context(), validRequest())
	require.NoError(t, err, "a query that names none is sent as before")

	source := signals.Source{PluginID: testPlugin, ProviderID: testPlugin, DatasourceUID: "d1"}
	evaluators = []signals.Evaluator{{Name: "promql", Source: source}}
	evaluating := client()
	_, err = evaluating.Query(t.Context(), named)
	require.NoError(t, err, "a client that has read no catalog reads that of the connection first")
	// A connection with no datasource lists no evaluator, which takes nothing back of what the plugin said.
	evaluators = nil
	_, err = evaluating.Describe(t.Context(), signals.DescribeRequest{Connection: "other"})
	require.NoError(t, err)
	_, err = evaluating.Query(t.Context(), named)
	require.NoError(t, err)
	require.Equal(t, []string{"", "d1", "d1"}, asked)
}
