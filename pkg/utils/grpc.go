package utils

import (
	"strings"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/stats"

	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/pkg/interceptors"
)

// StreamingMethodFilter returns an otelgrpc Filter that skips long-lived
// streaming RPCs. These streams can run for the entire plugin lifetime and
// would produce never-ending spans, so they are covered by manual open-phase
// spans instead. Credential services and the signals service also own their
// spans: the generic stats handler observes peer status text before it can be
// admitted, and the client of a signals plugin replaces a plugin's text with a
// sentence of the SDK. Both server
// and client use this filter; other unary RPCs retain their normal telemetry.
// Skipped RPCs still carry the caller's W3C traceparent: the SDK's dial options
// and RegisterServerOpts install the interceptors.*Traceparent pair, which
// propagates it without opening a span.
func StreamingMethodFilter() otelgrpc.Filter {
	skip := []string{
		"/WatchConnections",
		".ResourceSources/Open",
		"/Stream",
		"/StreamMetrics",
		"/StreamResourceMetrics",
		"/WatchConnectionMetadata",
		"/WatchScopeValues",
		"/CommitSettings",
		"/StreamAction",
		"/Run",
	}
	return func(info *stats.RPCTagInfo) bool {
		// Both unary and stream credentials own terminal status admission, and so
		// does the signals service. Match the exact service, not a method suffix
		// shared by other APIs.
		full := strings.TrimPrefix(info.FullMethodName, "/")
		service, _, _ := strings.Cut(full, "/")
		switch service {
		case "omniview.sdk.credential.v1.CredentialPlugin", "omniview.sdk.credential.v1.CredentialBinding",
			"omniview.sdk.credential.v1.CredentialHost", "omniview.sdk.signals.v1.SignalsPlugin":
			return false
		}
		for _, suffix := range skip {
			if strings.HasSuffix(info.FullMethodName, suffix) {
				return false
			}
		}
		return true
	}
}

// RegisterServerOpts returns a list of gRPC server options with the necessary interceptors
// for the plugin SDK.
func RegisterServerOpts(opts []grpc.ServerOption, log logging.Logger) []grpc.ServerOption {
	unaryinterceptors, streaminterceptors := NewServerInterceptors(log)

	opts = append(opts,
		grpc.StatsHandler(otelgrpc.NewServerHandler(
			otelgrpc.WithFilter(StreamingMethodFilter()),
		)),
		grpc.ChainUnaryInterceptor(append([]grpc.UnaryServerInterceptor{interceptors.UnaryServerTraceparent()},
			unaryinterceptors...)...),
		grpc.ChainStreamInterceptor(append([]grpc.StreamServerInterceptor{interceptors.StreamServerTraceparent()},
			streaminterceptors...)...),
	)

	return opts
}

// NewServerInterceptors returns the default unary and stream interceptor chains
// for the plugin SDK gRPC server.
func NewServerInterceptors(log logging.Logger) ([]grpc.UnaryServerInterceptor, []grpc.StreamServerInterceptor) {
	return interceptors.DefaultUnaryInterceptors(log), interceptors.DefaultStreamInterceptors(log)
}
