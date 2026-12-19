package telemetry

import (
	"context"
	"runtime/pprof"

	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/embedded"
)

// SpanNameLabel is the only pprof label the SDK sets from spans. The host
// receiver keeps this label and omniview.profile.phase, and drops all others.
const SpanNameLabel = "span_name"

type localRootKey struct{}

// newSpanNameLabelProvider wraps tp so the goroutine that runs a local root
// span carries the pprof label span_name=<root span name>. It sets no other
// label: no trace_id, no span_id. Child spans inherit the label. It labels
// only while the profiler runs.
func newSpanNameLabelProvider(tp trace.TracerProvider) trace.TracerProvider {
	return &labelProvider{tp: tp}
}

type labelProvider struct {
	embedded.TracerProvider
	tp trace.TracerProvider
}

func (p *labelProvider) Tracer(name string, opts ...trace.TracerOption) trace.Tracer {
	return &labelTracer{tr: p.tp.Tracer(name, opts...)}
}

type labelTracer struct {
	embedded.Tracer
	tr trace.Tracer
}

func (t *labelTracer) Start(
	ctx context.Context, name string, opts ...trace.SpanStartOption,
) (context.Context, trace.Span) {
	parent := ctx
	ctx, span := t.tr.Start(ctx, name, opts...)
	if name == "" || !profileLabelsOn.Load() || parent.Value(localRootKey{}) != nil {
		return ctx, span
	}
	ctx = context.WithValue(ctx, localRootKey{}, struct{}{})
	labeled := pprof.WithLabels(ctx, pprof.Labels(SpanNameLabel, name))
	pprof.SetGoroutineLabels(labeled)
	return labeled, &labelSpan{Span: span, restore: parent}
}

type labelSpan struct {
	trace.Span
	restore context.Context
}

func (s *labelSpan) End(opts ...trace.SpanEndOption) {
	s.Span.End(opts...)
	pprof.SetGoroutineLabels(s.restore)
}
