package traceprop

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc/metadata"
)

func spanContext(t *testing.T) context.Context {
	t.Helper()
	tid, _ := trace.TraceIDFromHex("0af7651916cd43dd8448eb211c80319c")
	sid, _ := trace.SpanIDFromHex("b7ad6b7169203331")
	state, err := trace.ParseTraceState("vendor=secret")
	if err != nil {
		t.Fatal(err)
	}
	return trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: tid, SpanID: sid, TraceFlags: trace.FlagsSampled, TraceState: state,
	}))
}

const want = "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"

func TestInjectReplacesOnlyTraceparent(t *testing.T) {
	ctx := metadata.AppendToOutgoingContext(spanContext(t), Header, "stale", "x-keep", "1")
	md, _ := metadata.FromOutgoingContext(Inject(ctx))
	if got := md.Get(Header); len(got) != 1 || got[0] != want {
		t.Fatalf("traceparent = %v", got)
	}
	if md.Get("x-keep")[0] != "1" || len(md.Get("tracestate")) != 0 {
		t.Fatalf("unexpected metadata %v", md)
	}
}

func TestInjectOnlyDropsOtherHeaders(t *testing.T) {
	ctx := metadata.AppendToOutgoingContext(spanContext(t), "baggage", "user=alice")
	md, _ := metadata.FromOutgoingContext(InjectOnly(ctx))
	if len(md) != 1 || md.Get(Header)[0] != want {
		t.Fatalf("metadata = %v", md)
	}
	bare := context.Background()
	if InjectOnly(bare) != bare {
		t.Fatal("a context with no span must be returned unchanged")
	}
}

func TestExtractNeedsExactlyOneHeader(t *testing.T) {
	ctx := Extract(context.Background(), metadata.Pairs(Header, want, "tracestate", "vendor=secret"))
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsRemote() || sc.TraceID().String() != "0af7651916cd43dd8448eb211c80319c" || sc.TraceState().Len() != 0 {
		t.Fatalf("span context = %+v", sc)
	}
	ctx = Extract(context.Background(), metadata.Pairs(Header, want, Header, want))
	if trace.SpanContextFromContext(ctx).IsValid() {
		t.Fatal("two traceparents must be ignored")
	}
	incoming := metadata.NewIncomingContext(context.Background(), metadata.Pairs(Header, want))
	if !trace.SpanContextFromContext(ExtractIncoming(incoming)).IsValid() {
		t.Fatal("ExtractIncoming must read the incoming header")
	}
}
