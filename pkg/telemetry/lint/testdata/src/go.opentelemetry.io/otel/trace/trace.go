// Package trace is a minimal stub of go.opentelemetry.io/otel/trace for analyzer tests.
package trace

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
)

type SpanStartOption interface{}
type SpanEndOption interface{}
type EventOption interface{}

type Span interface {
	End(options ...SpanEndOption)
	SetAttributes(kv ...attribute.KeyValue)
	RecordError(err error)
	AddEvent(name string, opts ...EventOption)
}

type Tracer interface {
	Start(ctx context.Context, spanName string, opts ...SpanStartOption) (context.Context, Span)
}

func WithAttributes(attrs ...attribute.KeyValue) SpanStartOption { return nil }

func SpanFromContext(ctx context.Context) Span { return nil }
