package tools

import (
	"context"
	"encoding/json"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	toolspb "github.com/omniviewdev/plugin-sdk/proto/v1/tools"
)

// PluginServer serves a tools provider over gRPC.
type PluginServer struct {
	toolspb.UnimplementedToolsPluginServer

	Impl Provider
}

func grpcCodeForToolsError(err error) codes.Code {
	if s, ok := status.FromError(err); ok && s.Code() != codes.OK {
		return s.Code()
	}
	switch {
	case errors.Is(err, context.Canceled):
		return codes.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return codes.DeadlineExceeded
	case errors.Is(err, ErrToolNotFound):
		return codes.NotFound
	case errors.Is(err, ErrConnectionRequired):
		return codes.FailedPrecondition
	default:
		switch resourcev2.ErrorCode(err) {
		case "INVALID_REQUEST":
			return codes.InvalidArgument
		case "NOT_FOUND":
			return codes.NotFound
		case ErrorPermissionDenied, "FORBIDDEN":
			return codes.PermissionDenied
		case "UNSUPPORTED", "RESET_REQUIRED":
			return codes.FailedPrecondition
		}
		return codes.Internal
	}
}

func toolCatalogStatus(err error) error {
	if errors.Is(err, sdkaction.ErrLimit) {
		return status.Error(codes.ResourceExhausted, "Tool catalog exceeds limit.")
	}
	return status.Error(codes.Internal, "Invalid tool catalog.")
}

func (s *PluginServer) admittedCatalog(ctx *types.PluginContext) ([]sdkaction.Descriptor, error) {
	if manager, ok := s.Impl.(*Manager); ok {
		// The server only marshals this immutable catalog; no discovery copy required.
		return manager.catalog, nil
	}
	catalog, err := s.Impl.ListTools(ctx)
	if err != nil {
		return nil, status.Error(grpcCodeForToolsError(err), "Tool discovery failed.")
	}
	if err := validateToolCatalog(catalog); err != nil {
		return nil, toolCatalogStatus(err)
	}
	return catalog, nil
}

// ListTools returns the provider's tool descriptors for the caller's plugin context.
func (s *PluginServer) ListTools(
	ctx context.Context,
	in *toolspb.ListToolsRequest,
) (*toolspb.ListToolsResponse, error) {
	if in.GetContractVersion() != ContractVersion {
		return nil, status.Error(codes.FailedPrecondition, "Unsupported tools contract.")
	}
	descriptors, err := s.admittedCatalog(types.PluginContextFromContext(ctx))
	if err != nil {
		return nil, err
	}
	out := &toolspb.ListToolsResponse{
		ContractVersion: ContractVersion,
		DescriptorsJson: make([][]byte, len(descriptors)),
	}
	for i := range descriptors {
		raw, err := json.Marshal(&descriptors[i])
		if err != nil {
			return nil, status.Error(codes.Internal, "Invalid tool descriptor.")
		}
		out.DescriptorsJson[i] = raw
	}
	return out, nil
}

// CallTool invokes the provider and maps provider errors to gRPC status codes.
func (s *PluginServer) CallTool(
	ctx context.Context,
	in *toolspb.CallToolRequest,
) (*toolspb.CallToolResponse, error) {
	if in.GetContractVersion() != ContractVersion {
		return nil, status.Error(codes.FailedPrecondition, "Unsupported tools contract.")
	}
	if in.GetExpectedDescriptorDigest() == "" {
		return nil, status.Error(codes.FailedPrecondition, "Expected tool descriptor digest is required.")
	}
	// Empty metadata selectors must not disappear during context extraction.
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		if ids, present := md["omniview-connection-id"]; present && (len(ids) != 1 || ids[0] == "") {
			return nil, status.Error(codes.InvalidArgument, "Selected tool connection must be nonempty and singular.")
		}
	}
	input := CallInput{
		Name:                     in.GetName(),
		Arguments:                in.GetArguments(),
		DelegationToken:          in.GetDelegationToken(),
		ExpectedDescriptorDigest: in.GetExpectedDescriptorDigest(),
	}
	if in.GetRoute() != nil {
		route, err := resourcev2.FromProtoAccessRoute(in.GetRoute())
		if err != nil {
			return nil, status.Error(grpcCodeForToolsError(err), "Invalid tool route.")
		}
		input.Route = &route
	}
	pc := types.PluginContextFromContext(ctx)
	if pc == nil {
		// Raw RPC callers need no identity metadata, but retain RPC lifetime.
		pc = &types.PluginContext{Context: ctx}
	}
	result, err := s.callTool(pc, input)
	if err != nil {
		return nil, status.Error(grpcCodeForToolsError(err), "Tool call failed.")
	}
	return resultToProto(result), nil
}

func (s *PluginServer) callTool(ctx *types.PluginContext, input CallInput) (*Result, error) {
	// Manager already fences and validates against its immutable registration.
	if manager, ok := s.Impl.(*Manager); ok {
		return manager.CallTool(ctx, input)
	}
	descriptors, err := s.admittedCatalog(ctx)
	if err != nil {
		return nil, err
	}
	descriptor, err := findToolDescriptor(descriptors, input.Name)
	if err != nil {
		return nil, err
	}
	digest, err := sdkaction.DescriptorDigest(*descriptor)
	if err != nil {
		return nil, status.Error(codes.Internal, "Invalid tool descriptor.")
	}
	if err := validateToolCall(descriptor, digest, input, nil); err != nil {
		return nil, err
	}
	if err := validateToolRoute(descriptor.Scope, ctx, input.Route); err != nil {
		return nil, err
	}
	result, err := s.Impl.CallTool(ctx, input)
	if err != nil {
		return nil, err
	}
	return finishDeclaredResult(result, descriptor.OutputSchema), nil
}
