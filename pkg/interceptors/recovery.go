package interceptors

import (
	"context"
	"runtime/debug"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/internal/auditwire"
	logging "github.com/omniviewdev/plugin-sdk/log"
)

// UnaryPanicRecovery returns a unary server interceptor that recovers from panics,
// logs the stack trace, and returns a codes.Internal gRPC error.
func UnaryPanicRecovery(log logging.Logger) grpc.UnaryServerInterceptor {
	if log == nil {
		log = logging.Default()
	}
	return func(
		ctx context.Context,
		req any,
		info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (resp any, err error) {
		defer func() {
			if r := recover(); r != nil {
				if auditwire.IsMethod(info.FullMethod) {
					log.Errorw(ctx, "audit provider panic recovered", "method", info.FullMethod)
					err = status.Error(codes.Internal, "audit evidence is unavailable")
					return
				}
				stack := debug.Stack()
				log.Errorw(ctx, "panic recovered in unary rpc",
					"method", info.FullMethod,
					"panic", r,
					"stack", string(stack),
				)
				err = status.Error(codes.Internal, "panic in "+info.FullMethod)
			}
		}()
		return handler(ctx, req)
	}
}

// StreamPanicRecovery returns a stream server interceptor that recovers from panics,
// logs the stack trace, and returns a codes.Internal gRPC error.
func StreamPanicRecovery(log logging.Logger) grpc.StreamServerInterceptor {
	if log == nil {
		log = logging.Default()
	}
	return func(
		srv any,
		ss grpc.ServerStream,
		info *grpc.StreamServerInfo,
		handler grpc.StreamHandler,
	) (err error) {
		defer func() {
			if r := recover(); r != nil {
				stack := debug.Stack()
				log.Errorw(ss.Context(), "panic recovered in stream rpc",
					"method", info.FullMethod,
					"panic", r,
					"stack", string(stack),
				)
				err = status.Error(codes.Internal, "panic in "+info.FullMethod)
			}
		}()
		return handler(srv, ss)
	}
}
