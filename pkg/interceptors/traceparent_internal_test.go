package interceptors

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

const (
	testTraceparent = "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"
	testTraceID     = "0af7651916cd43dd8448eb211c80319c"
)

func callerContext(t *testing.T) (context.Context, *tracetest.SpanRecorder) {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	ctx, span := provider.Tracer("test").Start(context.Background(), "caller")
	t.Cleanup(func() { span.End() })
	state, err := trace.ParseTraceState("vendor=secret")
	require.NoError(t, err)
	ctx = trace.ContextWithSpanContext(ctx, span.SpanContext().WithTraceState(state))
	ctx = metadata.AppendToOutgoingContext(ctx, "traceparent", "stale", "baggage", "user=alice", "x-keep", "1")
	return ctx, recorder
}

func assertOutgoingTraceparentOnly(ctx context.Context, t *testing.T, want trace.SpanContext) {
	t.Helper()
	md, _ := metadata.FromOutgoingContext(ctx)
	require.Len(t, md.Get("traceparent"), 1)
	assert.Contains(t, md.Get("traceparent")[0], want.TraceID().String())
	assert.Contains(t, md.Get("traceparent")[0], want.SpanID().String())
	assert.Empty(t, md.Get("tracestate"))
	assert.Equal(t, []string{"1"}, md.Get("x-keep"), "other headers are kept")
}

func TestClientTraceparentSetsOnlyTraceparent(t *testing.T) {
	ctx, recorder := callerContext(t)
	want := trace.SpanContextFromContext(ctx)
	var sent context.Context
	err := UnaryClientTraceparent()(ctx, "/svc/M", nil, nil, nil,
		func(c context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
			sent = c
			return nil
		})
	require.NoError(t, err)
	assertOutgoingTraceparentOnly(sent, t, want)

	_, err = StreamClientTraceparent()(ctx, &grpc.StreamDesc{}, nil, "/svc/S",
		func(c context.Context, _ *grpc.StreamDesc, _ *grpc.ClientConn, _ string,
			_ ...grpc.CallOption,
		) (grpc.ClientStream, error) {
			sent = c
			return &mockClientStream{}, nil
		})
	require.NoError(t, err)
	assertOutgoingTraceparentOnly(sent, t, want)
	assert.Len(t, recorder.Started(), 1, "only the caller span; the interceptors open none")
}

func TestClientTraceparentDropsStaleHeaderWithoutSpan(t *testing.T) {
	ctx := metadata.AppendToOutgoingContext(context.Background(), "traceparent", testTraceparent)
	var sent context.Context
	err := UnaryClientTraceparent()(ctx, "/svc/M", nil, nil, nil,
		func(c context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
			sent = c
			return nil
		})
	require.NoError(t, err)
	md, _ := metadata.FromOutgoingContext(sent)
	assert.Empty(t, md.Get("traceparent"))
}

func TestServerTraceparentAdoptsCallerWithoutServerSpan(t *testing.T) {
	incoming := metadata.Pairs("traceparent", testTraceparent, "tracestate", "vendor=secret")
	ctx := metadata.NewIncomingContext(context.Background(), incoming)
	var got trace.SpanContext
	_, err := UnaryServerTraceparent()(ctx, nil, &grpc.UnaryServerInfo{FullMethod: "/svc/M"},
		func(c context.Context, _ any) (any, error) {
			got = trace.SpanContextFromContext(c)
			return struct{}{}, nil
		})
	require.NoError(t, err)
	assert.True(t, got.IsRemote())
	assert.Equal(t, testTraceID, got.TraceID().String())
	assert.Empty(t, got.TraceState().String(), "tracestate is never adopted")

	err = StreamServerTraceparent()(nil, &mockServerStream{ctx: ctx}, &grpc.StreamServerInfo{FullMethod: "/svc/S"},
		func(_ any, ss grpc.ServerStream) error {
			got = trace.SpanContextFromContext(ss.Context())
			return nil
		})
	require.NoError(t, err)
	assert.Equal(t, testTraceID, got.TraceID().String())
}

func TestServerTraceparentKeepsLocalServerSpan(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("traceparent", testTraceparent))
	ctx, span := provider.Tracer("test").Start(ctx, "otelgrpc-server")
	defer span.End()
	var got trace.SpanContext
	_, err := UnaryServerTraceparent()(ctx, nil, &grpc.UnaryServerInfo{FullMethod: "/svc/M"},
		func(c context.Context, _ any) (any, error) {
			got = trace.SpanContextFromContext(c)
			return struct{}{}, nil
		})
	require.NoError(t, err)
	assert.Equal(t, span.SpanContext(), got)
}

func TestServerTraceparentIgnoresAmbiguousHeader(t *testing.T) {
	ctx := metadata.NewIncomingContext(context.Background(),
		metadata.Pairs("traceparent", testTraceparent, "traceparent", testTraceparent))
	var got trace.SpanContext
	_, err := UnaryServerTraceparent()(ctx, nil, &grpc.UnaryServerInfo{FullMethod: "/svc/M"},
		func(c context.Context, _ any) (any, error) {
			got = trace.SpanContextFromContext(c)
			return struct{}{}, nil
		})
	require.NoError(t, err)
	assert.False(t, got.IsValid())
}

// mockClientStream is a placeholder grpc.ClientStream; the tests never use it.
type mockClientStream struct{ grpc.ClientStream }
