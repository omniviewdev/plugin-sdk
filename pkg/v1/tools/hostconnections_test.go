package tools

import (
	"context"
	"encoding/json"
	"testing"

	logging "github.com/omniviewdev/plugin-sdk/log"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostconnections"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func TestReviewedFailuresOverGRPC(t *testing.T) {
	cases := map[string]string{"GRANT_DENIED": "Cross-plugin connection access is not permitted.", "CONNECTION_NOT_STARTED": "The owner connection is not started.", "OWNER_UNAVAILABLE": "The connection owner is unavailable.", "DELEGATION_NOT_ACTIVE": "The delegated tool call is not active.", "CONFLICT": "The object changed during the update.", "TIMEOUT": "The operation timed out.", "UNSUPPORTED": "The operation is not supported."}
	for code, text := range cases {
		t.Run(code, func(t *testing.T) {
			tool := validTool("failure", sdkaction.ScopePlugin, sdkaction.EffectWrite)
			tool.Handler = func(*types.PluginContext, json.RawMessage) (*Result, error) {
				return nil, &resourcev2.ResourceOperationError{Code: code, Message: "secret", Err: context.DeadlineExceeded}
			}
			manager, err := NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{tool}})
			require.NoError(t, err)
			result, err := newWireClient(t, manager).CallTool(&types.PluginContext{Context: context.Background()}, toolCall(t, tool.Descriptor, `{}`))
			require.NoError(t, err)
			require.True(t, result.IsError)
			require.Equal(t, code, result.ErrorCode)
			require.Equal(t, text, result.Content[0].Text)
			require.Empty(t, result.StructuredContent)
		})
	}
}
func TestOwnerToolRequiresBindingAndToken(t *testing.T) {
	called := false
	tool := validTool("borrowed", sdkaction.ScopeConnection, sdkaction.EffectRead)
	tool.ConnectionOwner = "kubernetes"
	tool.Handler = func(*types.PluginContext, json.RawMessage) (*Result, error) {
		called = true
		return TextResult("unexpected"), nil
	}
	manager, err := NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{tool}})
	require.NoError(t, err)
	ctx := &types.PluginContext{Context: context.Background()}
	input := toolCall(t, tool.Descriptor, `{}`)
	input.Route = &resourcev2.AccessRoute{Connection: "id"}
	input.DelegationToken = []byte("token")
	_, err = manager.CallTool(ctx, input)
	require.ErrorIs(t, err, hostconnections.ErrHostConnectionsUnavailable)
	require.False(t, called)

	conn, err := grpc.NewClient("passthrough:///unused", grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer conn.Close()
	binding := &hostconnections.Binding{}
	require.NoError(t, binding.Bind(conn))
	manager.BindHostConnections(binding)
	input.DelegationToken = nil
	_, err = manager.CallTool(ctx, input)
	require.ErrorIs(t, err, hostconnections.ErrHostConnectionsUnavailable)
	require.False(t, called)
	tool.Scope = sdkaction.ScopePlugin
	_, err = NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{tool}})
	require.Error(t, err)
}

func TestOwnerToolDoesNotLeaseLocalRegistry(t *testing.T) {
	conn, err := grpc.NewClient("passthrough:///unused", grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer conn.Close()
	binding := &hostconnections.Binding{}
	require.NoError(t, binding.Bind(conn))
	tool := validTool("borrowed", sdkaction.ScopeConnection, sdkaction.EffectRead)
	tool.ConnectionOwner = "owner"
	tool.Handler = func(pc *types.PluginContext, _ json.RawMessage) (*Result, error) {
		if _, err := hostconnections.FromContext(pc.Context); err != nil {
			return nil, err
		}
		return TextResult(pc.Connection.ID), nil
	}
	manager, err := NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{tool}})
	require.NoError(t, err)
	manager.BindHostConnections(binding)
	client := newWireClient(t, manager)
	listed, err := client.ListTools(nil)
	require.NoError(t, err)
	require.Equal(t, "owner", listed[0].ConnectionOwner)
	input := toolCall(t, listed[0], `{}`)
	input.Route = &resourcev2.AccessRoute{Connection: "id"}
	input.DelegationToken = []byte("token")
	result, err := client.CallTool(&types.PluginContext{Context: context.Background()}, input)
	require.NoError(t, err)
	require.Equal(t, "id", result.Content[0].Text)
}
