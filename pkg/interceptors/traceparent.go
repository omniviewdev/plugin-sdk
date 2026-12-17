package interceptors

import (
	"context"

	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"

	"github.com/omniviewdev/plugin-sdk/internal/traceprop"
)

// UnaryClientTraceparent returns a unary client interceptor that sends the W3C
// traceparent of the caller's span, and no baggage or tracestate. It starts no
// span.
func UnaryClientTraceparent() grpc.UnaryClientInterceptor {
	return func(
		ctx context.Context,
		method string,
		req, reply any,
		cc *grpc.ClientConn,
		invoker grpc.UnaryInvoker,
		opts ...grpc.CallOption,
	) error {
		return invoker(traceprop.Inject(ctx), method, req, reply, cc, opts...)
	}
}

// StreamClientTraceparent is UnaryClientTraceparent for streams. It starts no
// span, so a stream that lives as long as the plugin leaves no open span behind.
func StreamClientTraceparent() grpc.StreamClientInterceptor {
	return func(
		ctx context.Context,
		desc *grpc.StreamDesc,
		cc *grpc.ClientConn,
		method string,
		streamer grpc.Streamer,
		opts ...grpc.CallOption,
	) (grpc.ClientStream, error) {
		return streamer(traceprop.Inject(ctx), desc, cc, method, opts...)
	}
}

// serverTraceparent parents the handler's context on the caller's traceparent
// when no local server span exists, which is the case for every RPC the
// otelgrpc filter skips. A remote parent the stats handler extracted is
// replaced, so its tracestate does not reach the handler.
func serverTraceparent(ctx context.Context) context.Context {
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() && !sc.IsRemote() {
		return ctx
	}
	return traceprop.ExtractIncoming(ctx)
}

// UnaryServerTraceparent returns a unary server interceptor that adopts the
// caller's W3C traceparent as the remote parent where no server span exists.
// It starts no span.
func UnaryServerTraceparent() grpc.UnaryServerInterceptor {
	return func(
		ctx context.Context,
		req any,
		_ *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (any, error) {
		return handler(serverTraceparent(ctx), req)
	}
}

// StreamServerTraceparent is UnaryServerTraceparent for streams. It starts no
// span, so a long-lived stream holds none open.
func StreamServerTraceparent() grpc.StreamServerInterceptor {
	return func(
		srv any,
		ss grpc.ServerStream,
		_ *grpc.StreamServerInfo,
		handler grpc.StreamHandler,
	) error {
		ctx := serverTraceparent(ss.Context())
		if ctx == ss.Context() {
			return handler(srv, ss)
		}
		return handler(srv, &wrappedServerStream{ServerStream: ss, ctx: ctx})
	}
}
