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

// A plugin that was built before the selection of rows refuses it, and one that does not heed it would answer with the
// lines of other sources. It is sent only to a plugin whose catalog says that it takes one.
func TestASelectionOfRowsIsSentOnlyToAPluginThatTakesOne(t *testing.T) {
	var asked []*signals.Selection
	logs := signals.Descriptor{
		ID: "pod.logs", Kind: signals.KindLogs, Display: "Logs",
		Applies: signals.Applies{Connection: true}, Source: signals.Source{PluginID: testPlugin, Native: true},
	}
	provider := &fake{t: t}
	provider.describe = func(context.Context, signals.DescribeRequest) (signals.Catalog, error) {
		return signals.Catalog{Epoch: "e1", Descriptors: []signals.Descriptor{logs}}, nil
	}
	provider.query = func(_ context.Context, r signals.QueryRequest) (signals.QueryResponse, error) {
		asked = append(asked, r.Window.Rows.Selection)
		return signals.QueryResponse{}, nil
	}
	client := func() *signalsplugin.Client {
		return signalsplugin.NewClient(serve(t, func(s *grpc.Server) { signalsplugin.RegisterServer(s, provider) }))
	}
	selection := &signals.Selection{Include: []string{"api-1/main"}}
	request := validRequest()
	request.Window = signals.ReadWindow{Rows: &signals.RowsRead{Limit: 10, Order: signals.OrderNewestFirst}}

	_, err := client().Query(t.Context(), request)
	require.NoError(t, err, "a read with no selection is sent as before")
	request.Window.Rows.Selection = selection
	_, err = client().Query(t.Context(), request)
	require.Equal(t, codes.Unimplemented, status.Code(err))
	logs.SelectsRows = true
	_, err = client().Query(t.Context(), request)
	require.NoError(t, err)
	require.Equal(t, []*signals.Selection{nil, selection}, asked)
}
