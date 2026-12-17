package hot

import (
	"context"
	"fmt"

	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"

	"github.com/omniviewdev/plugin-sdk/log"
)

var tracer trace.Tracer

var sourceLog = zap.S().Named("source") // ok: hoisted

type event struct{ kind string }

func handlers(ctx context.Context, kind string, events <-chan event) {
	enqueue := func(k string) {
		zap.S().Named("source").Debugw("source event ignored", "kind", k) // want `logger-per-call: logger derived with Named\(\) on every Debugw call inside a loop or callback`
	}
	enqueue(kind)
	sourceLog.Debugw("fine")
	log.Default().Named("metric.client").Debugw(ctx, "x") // want `logger-per-call: logger derived with Named\(\) on every Debugw call:`
	zap.L().With(zap.String("k", "v")).Info("x")          // want `logger-per-call: logger derived with With\(\)`

	_, s1 := tracer.Start(ctx, "kubernetes."+kind+".list") // want `dynamic-span-name: span name is built at runtime`
	defer s1.End()
	_, s2 := tracer.Start(ctx, fmt.Sprintf("sdk.%s.open", kind)) // want `dynamic-span-name`
	defer s2.End()
	_, s3 := tracer.Start(ctx, "kubernetes.resource.list") // ok
	defer s3.End()
	_, s4 := tracer.Start(ctx, opSpanName(kind)) // ok: helper drawing from a closed set
	defer s4.End()
	method := "/omniview.Credential/Get"
	_, s5 := tracer.Start(ctx, method) // ok: variable (gRPC method names are bounded)
	defer s5.End()

	for ev := range events {
		_, span := tracer.Start(ctx, "watch.event") // want `span-per-event: span started on every iteration of an event loop`
		_ = ev
		span.End()
	}
	for {
		select {
		case ev := <-events:
			_, span := tracer.Start(ctx, "watch.event") // want `span-per-event`
			_ = ev
			span.End()
		case <-ctx.Done():
			return
		}
	}
}

func opSpanName(action string) string {
	switch action {
	case "rollback":
		return "helm.release.rollback"
	}
	return "helm.release.other"
}

// startNamed is a pass-through wrapper: its callers are checked instead.
func startNamed(ctx context.Context, name string) (context.Context, trace.Span) {
	return tracer.Start(ctx, name)
}

func perItem(ctx context.Context, items []string) {
	for range items {
		_, span := startNamed(ctx, "item.process") // ok: bounded slice, not an event loop
		span.End()
	}
}
