package logsv2

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	resourceplugin "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	logsv2pb "github.com/omniviewdev/plugin-sdk/proto/v2/logs"
)

// RegisterLogPluginServer registers the log service. It keeps the generated handlers, except
// that the requests that create or change a session are admitted before generated decoding, so
// that a refusal reaches the caller with its classification and no provider code has run.
func RegisterLogPluginServer(registrar grpc.ServiceRegistrar, server logsv2pb.LogPluginServer) {
	descriptor := logsv2pb.LogPlugin_ServiceDesc
	descriptor.Methods = append([]grpc.MethodDesc(nil), descriptor.Methods...)
	for i := range descriptor.Methods {
		switch descriptor.Methods[i].MethodName {
		case "CreateSession":
			descriptor.Methods[i].Handler = admitted("CreateSession", logsv2pb.LogPluginServer.CreateSession)
		case "UpdateSelection":
			descriptor.Methods[i].Handler = admitted("UpdateSelection", logsv2pb.LogPluginServer.UpdateSelection)
		}
	}
	registrar.RegisterService(&descriptor, server)
}

// admitted is the handler of a method whose request is admitted whole before it is decoded.
func admitted[T any, PT interface {
	*T
	proto.Message
}, Reply any](
	method string, call func(logsv2pb.LogPluginServer, context.Context, PT) (Reply, error),
) grpc.MethodHandler {
	return func(
		server any, ctx context.Context, decode func(any) error, interceptor grpc.UnaryServerInterceptor,
	) (any, error) {
		request := PT(new(T))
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
			decoded, ok := message.(PT)
			if !ok {
				return nil, status.Error(codes.Internal, "Invalid logs request type.")
			}
			return call(provider, ctx, decoded)
		}
		if interceptor == nil {
			return handler(ctx, request)
		}
		return interceptor(ctx, request, &grpc.UnaryServerInfo{
			Server:     server,
			FullMethod: "/" + logsv2pb.LogPlugin_ServiceDesc.ServiceName + "/" + method,
		}, handler)
	}
}
