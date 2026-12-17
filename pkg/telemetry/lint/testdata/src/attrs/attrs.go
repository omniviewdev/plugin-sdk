package attrs

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

const keyOutcome = "omniview.outcome"

const outcomeKey attribute.Key = "omniview.outcome"

const badConst attribute.Key = "resource_id"

func good(ctx context.Context, tr trace.Tracer, h metric.Float64Histogram) {
	_, span := tr.Start(ctx, "resource.list", trace.WithAttributes(
		attribute.String("omniview.outcome", "success"),
		attribute.String(keyOutcome, "error"),
		attribute.String("omniview.op.name", "list"),        // enum: name token is fine
		attribute.String("omniview.connection.ref", "ab12"), // local pseudonym
		attribute.String("namespace", "default"),            // declared class: local
	))
	defer span.End()
	span.SetAttributes(outcomeKey.String("success"))
	h.Record(ctx, 1, metric.WithAttributes(attribute.Key("error.type").String("internal")))
	_ = attribute.KeyValue{Key: "omniview.outcome"}
}

func bad(ctx context.Context, tr trace.Tracer, key string, h metric.Float64Histogram) {
	_, span := tr.Start(ctx, "resource.list")
	defer span.End()
	span.SetAttributes(
		attribute.String("connection_id", "eks-prod"),  // want `sensitive-key: attribute key "connection_id" looks like a raw connection id .* \(also undeclared\)`
		attribute.String("resource.id", "pod-1"),       // want `sensitive-key: attribute key "resource.id" looks like a raw resource \(object\) name`
		attribute.String("resource.namespace", "kube"), // want `sensitive-key: .*"resource.namespace".*namespace name`
		attribute.String("url.path", "/v2/charts"),     // want `sensitive-key: .*"url.path"`
		attribute.Int("items", 3),                      // want `undeclared-key: attribute key "items" is not declared`
		attribute.String(key, "x"),                     // want `variable-key: attribute key is not a constant`
		attribute.Key(key).String("x"),                 // want `variable-key: attribute key is not a constant`
		badConst.String("x"),                           // want `sensitive-key: .*"resource_id"`
	)
	h.Record(ctx, 1, metric.WithAttributes(attribute.Bool("cluster", true))) // want `sensitive-key: .*"cluster"`
	_ = attribute.KeyValue{Key: attribute.Key(key)}                          // want `variable-key`
	// Benign suffixes make a sensitive token harmless.
	span.SetAttributes(attribute.Int("namespace_count", 3)) // want `undeclared-key: attribute key "namespace_count"`
	//telemetrylint:ignore undeclared-key migration tracked in OV-123
	span.SetAttributes(attribute.Int("legacy_items", 3))
}
