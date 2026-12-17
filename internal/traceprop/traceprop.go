// Package traceprop carries the W3C traceparent header, and nothing else, across
// SDK gRPC calls. Baggage and tracestate are caller-controlled text, so they are
// never copied by this package, whatever the process-wide OTel propagator does.
package traceprop

import (
	"context"

	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc/metadata"
)

// Header is the W3C trace context header name.
const Header = "traceparent"

// Value returns the traceparent of the span context in ctx, or "" when ctx has
// no valid span context. Trace state is never included.
func Value(ctx context.Context) string {
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsValid() {
		return ""
	}
	carrier := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(trace.ContextWithSpanContext(ctx, sc.WithTraceState(trace.TraceState{})), carrier)
	return carrier.Get(Header)
}

// Inject returns ctx with the outgoing traceparent set to ctx's span context,
// keeping every other outgoing header. A stale traceparent is removed when ctx
// has no valid span context.
func Inject(ctx context.Context) context.Context {
	md, _ := metadata.FromOutgoingContext(ctx)
	md = md.Copy()
	md.Delete(Header)
	if parent := Value(ctx); parent != "" {
		md.Set(Header, parent)
	}
	return metadata.NewOutgoingContext(ctx, md)
}

// InjectOnly returns ctx with outgoing metadata that holds the traceparent alone,
// dropping every header already set. It leaves ctx unchanged when ctx has no
// valid span context.
func InjectOnly(ctx context.Context) context.Context {
	parent := Value(ctx)
	if parent == "" {
		return ctx
	}
	return metadata.NewOutgoingContext(ctx, metadata.Pairs(Header, parent))
}

// Extract returns into with the remote span context named by the single
// traceparent in md. It returns into unchanged when md holds no traceparent,
// more than one, or one that does not parse.
func Extract(into context.Context, md metadata.MD) context.Context {
	values := md.Get(Header)
	if len(values) != 1 {
		return into
	}
	return propagation.TraceContext{}.Extract(into, propagation.MapCarrier{Header: values[0]})
}

// ExtractIncoming is Extract with ctx's own incoming metadata.
func ExtractIncoming(ctx context.Context) context.Context {
	md, _ := metadata.FromIncomingContext(ctx)
	return Extract(ctx, md)
}
