package tools

import (
	"context"
	"encoding/json"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	toolspb "github.com/omniviewdev/plugin-sdk/proto/v1/tools"
)

// PluginClient calls a remote tools provider over gRPC.
type PluginClient struct {
	client toolspb.ToolsPluginClient
}

var _ Provider = (*PluginClient)(nil)

// rpcContext extracts the caller's context for gRPC and returns a shallow copy
// of the PluginContext with its Context field cleared (to avoid redundant storage).
// This preserves the caller's cancellation/deadline on the gRPC call.
func rpcContext(ctx *types.PluginContext) (context.Context, *types.PluginContext) {
	if ctx == nil {
		return context.Background(), &types.PluginContext{}
	}
	grpcCtx := ctx.Context
	if grpcCtx == nil {
		grpcCtx = context.Background()
	}
	cp := *ctx
	cp.Context = nil
	return grpcCtx, &cp
}

// ListTools retrieves the remote tool descriptors using the caller's context.
func (p *PluginClient) ListTools(ctx *types.PluginContext) ([]sdkaction.Descriptor, error) {
	grpcCtx, pctx := rpcContext(ctx)
	resp, err := p.client.ListTools(
		types.WithPluginContext(grpcCtx, pctx),
		&toolspb.ListToolsRequest{ContractVersion: ContractVersion},
	)
	if err != nil {
		return nil, status.Error(status.Code(err), "Tool discovery failed.")
	}
	if resp.GetContractVersion() != ContractVersion {
		return nil, status.Error(codes.FailedPrecondition, "Unsupported tools contract.")
	}
	raw := resp.GetDescriptorsJson()
	if err := validateWireCatalog(raw); err != nil {
		return nil, toolCatalogStatus(err)
	}
	out := make([]sdkaction.Descriptor, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for i := range raw {
		if err := json.Unmarshal(raw[i], &out[i]); err != nil || validateToolLane(&out[i]) != nil {
			return nil, status.Error(codes.Internal, "Invalid tool descriptor.")
		}
		if _, exists := seen[out[i].ID]; exists {
			return nil, status.Error(codes.Internal, "Duplicate tool descriptor.")
		}
		seen[out[i].ID] = struct{}{}
	}
	return out, nil
}

// validateWireCatalog also protects typed callers that do not go through the
// strict protobuf codec, before descriptor storage or JSON decoding.
func validateWireCatalog(catalog [][]byte) error {
	if err := validateToolCatalogCount(len(catalog)); err != nil {
		return err
	}
	budget := newToolCatalogBudget()
	for _, raw := range catalog {
		if err := budget.add(len(raw)); err != nil {
			return err
		}
	}
	return nil
}

// CallTool invokes a remote tool using the caller's cancellation and deadline.
func (p *PluginClient) CallTool(ctx *types.PluginContext, input CallInput) (*Result, error) {
	if input.ExpectedDescriptorDigest == "" {
		return nil, status.Error(codes.FailedPrecondition, "Expected tool descriptor digest is required.")
	}
	if len(input.DelegationToken) != 0 && ctx != nil && ctx.Connection != nil {
		copyContext := *ctx
		copyContext.Connection = &types.Connection{ID: ctx.Connection.ID}
		ctx = &copyContext
	}
	descriptors, err := p.ListTools(ctx)
	if err != nil {
		return nil, err
	}
	selected, err := findToolDescriptor(descriptors, input.Name)
	if err != nil {
		return nil, err
	}
	digest, err := sdkaction.DescriptorDigest(*selected)
	if err != nil {
		return nil, status.Error(codes.Internal, "Invalid tool descriptor.")
	}
	if err := validateToolCall(selected, digest, input, nil); err != nil {
		return nil, status.Error(grpcCodeForToolsError(err), err.Error())
	}
	if ctx != nil && ctx.Connection != nil && ctx.Connection.ID == "" {
		return nil, resourcev2.NewError("INVALID_REQUEST", "Selected tool connection must not be empty.")
	}
	grpcCtx, pctx := rpcContext(ctx)
	request := &toolspb.CallToolRequest{
		Name:                     input.Name,
		Arguments:                input.Arguments,
		ContractVersion:          ContractVersion,
		DelegationToken:          input.DelegationToken,
		ExpectedDescriptorDigest: input.ExpectedDescriptorDigest,
	}
	if input.Route != nil {
		request.Route, err = resourcev2.ToProtoAccessRoute(*input.Route)
		if err != nil {
			return nil, err
		}
	}
	resp, err := p.client.CallTool(types.WithPluginContext(grpcCtx, pctx), request)
	if err != nil {
		return nil, status.Error(status.Code(err), "Tool call failed.")
	}
	return finishDeclaredResult(resultFromProto(resp), selected.OutputSchema), nil
}
