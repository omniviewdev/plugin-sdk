package spans

import (
	"context"
	"errors"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/omniviewdev/plugin-sdk/log"
)

var tracer trace.Tracer

// --- orphan-span ---

func orphan(ctx context.Context) {
	_, span := tracer.Start(context.Background(), "window.SaveState") // want `orphan-span: span started from context.Background\(\) although "ctx" is in scope`
	defer span.End()
}

func orphanTODO(ctx context.Context) {
	_, span := tracer.Start(context.TODO(), "x") // want `orphan-span: span started from context.TODO\(\)`
	defer span.End()
}

func orphanInClosure(ctx context.Context) {
	go func() {
		_, span := tracer.Start(context.Background(), "x") // want `orphan-span`
		defer span.End()
	}()
}

func detached(ctx context.Context) {
	_, span := tracer.Start(context.WithoutCancel(ctx), "x") // ok: keeps the parent span
	defer span.End()
}

func noCtx() {
	_, span := tracer.Start(context.Background(), "app.startup") // ok: no ctx to inherit
	defer span.End()
}

// startOp is a wrapper: it is a span starter too.
func startOp(ctx context.Context, name string) (context.Context, trace.Span) {
	return tracer.Start(ctx, name)
}

func viaWrapper(ctx context.Context) {
	_, span := startOp(context.Background(), "x") // want `orphan-span`
	defer span.End()
}

// --- lost-correlation ---

func correlation(ctx context.Context, h metric.Float64Histogram, l log.Logger) {
	h.Record(context.Background(), 1)                // want `lost-correlation: metric recorded with context.Background\(\)`
	l.Warnw(context.Background(), "plugin degraded") // want `lost-correlation: log call uses context.Background\(\)`
	h.Record(ctx, 1)
	l.Warnw(ctx, "fine")
}

// --- unended-span ---

func neverEnded(ctx context.Context) {
	ctx, span := tracer.Start(ctx, "x") // want `unended-span: span "span" is never ended`
	span.SetAttributes()
	_ = ctx
}

func discarded(ctx context.Context) {
	ctx, _ = tracer.Start(ctx, "x") // want `unended-span: span returned by Start is discarded`
	tracer.Start(ctx, "y")          // want `unended-span: span returned by Start is discarded`
}

func earlyReturn(ctx context.Context, fail bool) error {
	_, span := tracer.Start(ctx, "x")
	if fail {
		return errors.New("boom") // want `unended-span: span "span" started at line \d+ is not ended on this return`
	}
	span.End()
	return nil
}

func endedOnEveryPath(ctx context.Context, fail bool) error {
	_, span := tracer.Start(ctx, "x")
	if fail {
		span.RecordError(nil)
		span.End()
		return errors.New("boom")
	}
	span.End()
	return nil
}

func handedOff(ctx context.Context) {
	_, span := tracer.Start(ctx, "x")
	endSpan(span, nil)
}

func returned(ctx context.Context) (context.Context, trace.Span) {
	ctx, span := tracer.Start(ctx, "x")
	return ctx, span
}

func stored(ctx context.Context, s *holder) {
	_, s.span = tracer.Start(ctx, "x")
	_, span := tracer.Start(ctx, "y")
	s.other = span
}

func endedInClosure(ctx context.Context) func() {
	_, span := tracer.Start(ctx, "x")
	return func() { span.End() }
}

type holder struct{ span, other trace.Span }

func endSpan(s trace.Span, err error) { s.End() }
