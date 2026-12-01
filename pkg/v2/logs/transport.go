package logsv2

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	resourceplugin "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	logsv2pb "github.com/omniviewdev/plugin-sdk/proto/v2/logs"
)

// RegisterLogPluginServer registers the log service. It keeps the generated handlers, except
// that a create request is admitted before generated decoding, so that a refusal reaches the
// caller with its classification and no provider code has run.
func RegisterLogPluginServer(registrar grpc.ServiceRegistrar, server logsv2pb.LogPluginServer) {
	descriptor := logsv2pb.LogPlugin_ServiceDesc
	descriptor.Methods = append([]grpc.MethodDesc(nil), descriptor.Methods...)
	for i := range descriptor.Methods {
		if descriptor.Methods[i].MethodName == "CreateSession" {
			descriptor.Methods[i].Handler = createSessionHandler
		}
	}
	registrar.RegisterService(&descriptor, server)
}

func createSessionHandler(
	server any, ctx context.Context, decode func(any) error, interceptor grpc.UnaryServerInterceptor,
) (any, error) {
	request := new(logsv2pb.CreateSessionRequest)
	envelope := resourceplugin.NewUtilityTransportEnvelope(request, nil)
	if err := decode(envelope); err != nil {
		return nil, err
	}
	if err := envelope.AdmissionError(); err != nil {
		return nil, resourceplugin.ResourceRPCError(err)
	}
	handler := func(ctx context.Context, message any) (any, error) {
		provider, ok := server.(logsv2pb.LogPluginServer)
		if !ok {
			return nil, status.Error(codes.Internal, "Invalid logs server.")
		}
		decoded, ok := message.(*logsv2pb.CreateSessionRequest)
		if !ok {
			return nil, status.Error(codes.Internal, "Invalid logs request type.")
		}
		return provider.CreateSession(ctx, decoded)
	}
	if interceptor == nil {
		return handler(ctx, request)
	}
	return interceptor(ctx, request, &grpc.UnaryServerInfo{
		Server:     server,
		FullMethod: "/" + logsv2pb.LogPlugin_ServiceDesc.ServiceName + "/CreateSession",
	}, handler)
}
