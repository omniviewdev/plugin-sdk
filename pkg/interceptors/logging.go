package interceptors

import (
	"context"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/internal/obs"
	logging "github.com/omniviewdev/plugin-sdk/log"
)

// logRPCError logs a failed RPC with its classification only. Error text can
// carry names, paths or provider output, so it is written at Debug alone, a
// level that stays in the local plugin log.
func logRPCError(ctx context.Context, log logging.Logger, msg, method string, duration time.Duration, err error) {
	st, _ := status.FromError(err)
	log.Errorw(ctx, msg,
		"method", method,
		"duration", duration.String(),
		"grpc_code", st.Code().String(),
		obs.KeyErrorType, obs.ErrorType(err),
	)
	if log.Enabled(ctx, logging.LevelDebug) {
		log.Debugw(ctx, msg+" (detail)", "method", method, "error", err)
	}
}

// UnaryLogging returns a unary interceptor that logs each RPC call with method,
// duration, and the error's class. Raw error text is logged only at Debug.
func UnaryLogging(log logging.Logger) grpc.UnaryServerInterceptor {
	if log == nil {
		log = logging.Default()
	}
	return func(
		ctx context.Context,
		req any,
		info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (any, error) {
		start := time.Now()
		resp, err := handler(ctx, req)
		duration := time.Since(start)
		if err != nil {
			logRPCError(ctx, log, "rpc call completed with error", info.FullMethod, duration, err)
		} else {
			log.Debugw(ctx, "rpc call completed",
				"method", info.FullMethod,
				"duration", duration.String(),
			)
		}
		return resp, err
	}
}

// StreamLogging returns a stream interceptor that logs stream open/close with
// method, duration, and the error's class. Raw error text is logged only at Debug.
func StreamLogging(log logging.Logger) grpc.StreamServerInterceptor {
	if log == nil {
		log = logging.Default()
	}
	return func(
		srv any,
		ss grpc.ServerStream,
		info *grpc.StreamServerInfo,
		handler grpc.StreamHandler,
	) error {
		start := time.Now()
		log.Debugw(ss.Context(), "stream opened", "method", info.FullMethod)
		err := handler(srv, ss)
		duration := time.Since(start)
		if err != nil {
			logRPCError(ss.Context(), log, "stream closed with error", info.FullMethod, duration, err)
		} else {
			log.Debugw(ss.Context(), "stream closed",
				"method", info.FullMethod,
				"duration", duration.String(),
			)
		}
		return err
	}
}
