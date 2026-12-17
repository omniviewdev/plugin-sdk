package interceptors

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	logging "github.com/omniviewdev/plugin-sdk/log"
)

const (
	// panicFrameLimit bounds the function frames kept in a panic summary.
	panicFrameLimit = 5
	// panicCallerDepth bounds the frames read from the panicking goroutine.
	panicCallerDepth = 64
	// panicFingerprintBytes is the fingerprint length before hex encoding.
	panicFingerprintBytes = 8
)

// panicSummary describes a recovered panic without its value, file paths or
// arguments: the innermost function names below the panic and a stable hash
// of them that groups repeats of the same crash.
type panicSummary struct {
	frames      []string
	fingerprint string
}

// summarizePanic reads the stack of the goroutine that is panicking. It must be
// called while a deferred function handles the panic, before the stack unwinds.
func summarizePanic() panicSummary {
	pcs := make([]uintptr, panicCallerDepth)
	n := runtime.Callers(1, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	var out []string
	pastPanic := false
	for {
		frame, more := frames.Next()
		fn := frame.Function
		switch {
		case fn == "runtime.gopanic":
			pastPanic = true
		case pastPanic && fn != "" && !strings.HasPrefix(fn, "runtime."):
			out = append(out, fn)
		}
		if !more || len(out) == panicFrameLimit {
			break
		}
	}
	sum := sha256.Sum256([]byte(strings.Join(out, "\n")))
	return panicSummary{frames: out, fingerprint: hex.EncodeToString(sum[:panicFingerprintBytes])}
}

// logPanic logs a recovered panic. The panic value and the full stack can hold
// request data and local paths, so they are written at Debug alone; Error gets
// the value's type, the function frames and the fingerprint.
func logPanic(ctx context.Context, log logging.Logger, msg, method string, recovered any) {
	summary := summarizePanic()
	log.Errorw(ctx, msg,
		"method", method,
		"panic_type", fmt.Sprintf("%T", recovered),
		"panic_frames", strings.Join(summary.frames, " < "),
		"panic_fingerprint", summary.fingerprint,
	)
	if log.Enabled(ctx, logging.LevelDebug) {
		log.Debugw(ctx, msg+" (detail)", "method", method, "panic", recovered, "stack", string(debug.Stack()))
	}
	// TODO(M1): count recovered panics as sdk.panics once the plugin telemetry
	// Provider (pkg/telemetry) exposes an OTel meter; this package has no meter
	// today (plan 05 §2.3, plan 09 item 1.3).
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
