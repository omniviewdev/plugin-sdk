package interceptors

import (
	"context"
	"runtime/debug"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry"
)

// logPanic logs a recovered panic. The panic value and the full stack can hold
// request data and local paths, so they are written at Debug alone; Error gets
// the value's type, the function frames and the fingerprint.
func logPanic(ctx context.Context, log logging.Logger, msg, method string, recovered any) {
	summary := telemetry.SummarizePanic(recovered)
	log.Errorw(ctx, msg,
		"method", method,
		"panic_type", summary.Type,
		"panic_frames", strings.Join(summary.Frames, " < "),
		"panic_fingerprint", summary.Fingerprint,
	)
	if log.Enabled(ctx, logging.LevelDebug) {
		log.Debugw(ctx, msg+" (detail)", "method", method, "panic", recovered, "stack", string(debug.Stack()))
	}
	telemetry.RecordPanic(ctx, "rpc", summary)
}

// UnaryPanicRecovery returns a unary server interceptor that recovers from panics,
// logs a summary of the panic, and returns a codes.Internal gRPC error.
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
				logPanic(ctx, log, "panic recovered in unary rpc", info.FullMethod, r)
				err = status.Error(codes.Internal, "panic in "+info.FullMethod)
			}
		}()
		return handler(ctx, req)
	}
}

// StreamPanicRecovery returns a stream server interceptor that recovers from panics,
// logs a summary of the panic, and returns a codes.Internal gRPC error.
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
				logPanic(ss.Context(), log, "panic recovered in stream rpc", info.FullMethod, r)
				err = status.Error(codes.Internal, "panic in "+info.FullMethod)
			}
		}()
		return handler(srv, ss)
	}
}
