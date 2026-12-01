package logsv2

import (
	"google.golang.org/grpc"

	logsv2pb "github.com/omniviewdev/plugin-sdk/proto/v2/logs"
)

// PluginServer adapts a log provider to gRPC and keeps the classification of its errors.
type PluginServer struct {
	logsv2pb.UnimplementedLogPluginServer

	Impl Provider
}

// RegisterLogPluginServer registers the log service of a provider.
func RegisterLogPluginServer(registrar grpc.ServiceRegistrar, server logsv2pb.LogPluginServer) {
	logsv2pb.RegisterLogPluginServer(registrar, server)
}
