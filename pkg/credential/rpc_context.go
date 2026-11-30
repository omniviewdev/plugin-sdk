package credential

import (
	"context"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otelcodes "go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
)

const (
	credentialScope   = "github.com/omniviewdev/plugin-sdk/credential" // #nosec G101 -- OTel scope name.
	credentialService = cw.Namespace + ".CredentialPlugin/"
	codeAttribute     = "rpc.grpc.status_code"
	failureAttribute  = "omniview.credential.failure_code"
	traceparent       = "traceparent"
)

// Forward only Deadline, Done and Err. An inherited Value (including outgoing
// metadata, plugin sessions, baggage or a custom cancellation cause) can carry
// another plugin's authority or profile. Do not use this context for the peer
// gate: only the original gRPC connection has the authenticated peer.
type rpcLifetime struct{ parent context.Context }

func (c rpcLifetime) Deadline() (time.Time, bool) { return c.parent.Deadline() }
func (c rpcLifetime) Done() <-chan struct{}       { return c.parent.Done() }
func (c rpcLifetime) Err() error                  { return c.parent.Err() }
func (rpcLifetime) Value(any) any                 { return nil }

// A trace link contains binary IDs and flags, not caller-controlled tracestate,
// baggage or a live span the recipient can annotate with unreviewed attributes.
func linkedLifetime(ctx context.Context) context.Context {
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsValid() {
		return rpcLifetime{ctx}
	}
	return trace.ContextWithSpanContext(rpcLifetime{ctx}, sc.WithTraceState(trace.TraceState{}))
}

func startClientTrace(ctx context.Context, method string) (context.Context, trace.Span) {
	ctx, span := otel.Tracer(credentialScope).Start(linkedLifetime(ctx), strings.TrimPrefix(method, "/"),
		trace.WithSpanKind(trace.SpanKindClient))
	// otelgrpc still runs propagators for filtered RPCs. Give the transport
	// only a nonrecording trace link; no application values or custom state.
	ctx = linkedLifetime(ctx)
	if !span.SpanContext().IsValid() {
		return ctx, span
	}
	carrier := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(ctx, carrier)
	if parent := carrier.Get(traceparent); parent != "" {
		// Construct an allowlist. In particular, never reattach baggage or
		// tracestate even when the shared otelgrpc propagator supports them.
		ctx = metadata.NewOutgoingContext(ctx, metadata.Pairs(traceparent, parent))
	}
	return ctx, span
}

func startServerTrace(ctx context.Context, method string) (context.Context, trace.Span) {
	parents := metadata.ValueFromIncomingContext(ctx, traceparent)
	var clean context.Context = rpcLifetime{ctx}
	if len(parents) == 1 {
		clean = propagation.TraceContext{}.Extract(clean, propagation.MapCarrier{traceparent: parents[0]})
	}
	name, full := strings.CutPrefix(method, "/")
	if !full {
		name = credentialService + method
	}
	return otel.Tracer(credentialScope).Start(clean, name, trace.WithSpanKind(trace.SpanKindServer))
}

// Only the terminal wrapper's own sanitized result can annotate this span.
// Never record an exception, peer message, slot, suggestion or rejection value.
func finishCredentialSpan(span trace.Span, err error) {
	if span.IsRecording() {
		code, kind := codes.OK, RequirementError(0)
		if err != nil {
			code = errorClass(err)
			span.SetStatus(otelcodes.Error, "")
			switch e := err.(type) { //nolint:errorlint // Match only our two final, admitted boundary errors.
			case classifiedError:
				kind = e.kind
			case *FailureError:
				kind = e.Kind
			}
		}
		span.SetAttributes(attribute.Int(codeAttribute, int(code)))
		if kind != 0 {
			span.SetAttributes(attribute.String(failureAttribute, kind.Error()))
		}
	}
	span.End()
}
