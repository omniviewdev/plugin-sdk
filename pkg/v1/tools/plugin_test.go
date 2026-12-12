package tools

import (
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	logging "github.com/omniviewdev/plugin-sdk/log"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/interceptors"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	toolspb "github.com/omniviewdev/plugin-sdk/proto/v1/tools"
)

// connectionEcho returns the connection ID seen by the handler so the test
// proves the connection crosses the gRPC boundary.
func connectionEcho(ctx *types.PluginContext, arguments json.RawMessage) (*Result, error) {
	return JSONResult(map[string]any{
		"connection": ctx.Connection.ID,
		"arguments":  arguments,
	})
}

func newWireClient(t *testing.T, impl Provider) *PluginClient {
	t.Helper()
	listener := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer(grpc.ChainUnaryInterceptor(interceptors.UnaryPluginContext()))
	toolspb.RegisterToolsPluginServer(server, &PluginServer{Impl: impl})
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := grpc.DialContext(ctx, "passthrough:///tools-contract", //nolint:staticcheck // bufconn test dial
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return listener.DialContext(ctx)
		}),
		grpc.WithChainUnaryInterceptor(sdk.ClientPluginContextInterceptor(logging.NewNop())),
		grpc.WithBlock(), //nolint:staticcheck // bufconn test dial
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return &PluginClient{client: toolspb.NewToolsPluginClient(conn)}
}

func TestWireRoundTrip(t *testing.T) {
	params := sdkaction.Schema{
		Properties:           map[string]sdkaction.SchemaProperty{"x": {Type: sdkaction.SchemaInteger}},
		Required:             []string{"x"},
		AdditionalProperties: new(false),
	}
	echo := Tool{
		Descriptor: sdkaction.Descriptor{
			ID:           "echo",
			Label:        "Echo",
			Description:  "echoes the connection",
			ParamsSchema: params.Ptr(),
			OutputSchema: sdkaction.Schema{}.Ptr(),
			Scope:        sdkaction.ScopeConnection,
			Effect:       sdkaction.EffectRead,
			Idempotent:   true,
			Presentation: &sdkaction.Presentation{Palette: new(false)},
		},
		Handler: connectionEcho,
	}
	fail := Tool{
		Descriptor: sdkaction.Descriptor{
			ID:           "fail",
			ParamsSchema: sdkaction.Schema{AdditionalProperties: new(false)}.Ptr(),
			Scope:        sdkaction.ScopePlugin,
			Effect:       sdkaction.EffectDestructive,
			Confirmation: &sdkaction.Confirmation{Title: "Remove data", Message: "Remove this data?", Label: "Remove"},
		},
		Handler: func(*types.PluginContext, json.RawMessage) (*Result, error) {
			return ErrorResult("nope"), nil
		},
	}
	manager, err := NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{echo, fail}})
	require.NoError(t, err)
	manager.BindConnectionContextProvider(toolRegistry(t, nil))
	client := newWireClient(t, manager)

	pc := types.NewPluginContext(context.Background(), "test", nil, nil, nil)
	descriptors, err := client.ListTools(pc)
	require.NoError(t, err)
	require.Equal(t, []sdkaction.Descriptor{echo.Descriptor, fail.Descriptor}, descriptors)

	ctx := types.NewPluginContextWithConnection(context.Background(), "test", nil, nil, &types.Connection{ID: "conn-1"})
	input := toolCall(t, descriptors[0], `{"x":7}`)
	input.Route = &resourcev2.AccessRoute{Connection: "conn-1"}
	res, err := client.CallTool(ctx, input)
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.JSONEq(t, `{"connection":"conn-1","arguments":{"x":7}}`, string(res.StructuredContent))
	require.Contains(t, res.Content[0].Text, `"connection": "conn-1"`)

	res, err = client.CallTool(pc, toolCall(t, descriptors[1], `{}`))
	require.NoError(t, err)
	require.True(t, res.IsError)
	require.Equal(t, "Tool execution failed.", res.Content[0].Text)
	require.Empty(t, res.StructuredContent)
}

func TestWireErrorCodes(t *testing.T) {
	tool := validTool("scoped", sdkaction.ScopeConnection, sdkaction.EffectRead)
	manager, err := NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{tool}})
	require.NoError(t, err)
	client := newWireClient(t, manager)

	pc := types.NewPluginContext(context.Background(), "test", nil, nil, nil)
	input := toolCall(t, tool.Descriptor, `{}`)
	_, err = client.CallTool(pc, input)
	require.Equal(t, codes.FailedPrecondition, status.Code(err))

	input.Name = "missing"
	_, err = client.CallTool(pc, input)
	require.ErrorIs(t, err, ErrToolNotFound)
}
