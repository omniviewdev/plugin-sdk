// Package metric is a minimal stub of go.opentelemetry.io/otel/metric for analyzer tests.
package metric

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
)

type Option interface{}

func WithUnit(u string) Option                              { return nil }
func WithDescription(d string) Option                       { return nil }
func WithExplicitBucketBoundaries(bounds ...float64) Option { return nil }
func WithAttributes(attrs ...attribute.KeyValue) Option     { return nil }

type Float64Histogram interface {
	Record(ctx context.Context, v float64, opts ...Option)
}
type Int64Histogram interface {
	Record(ctx context.Context, v int64, opts ...Option)
}
type Int64Counter interface {
	Add(ctx context.Context, v int64, opts ...Option)
}
type Int64UpDownCounter interface {
	Add(ctx context.Context, v int64, opts ...Option)
}
type Int64ObservableGauge interface{ observable() }

type Meter interface {
	Float64Histogram(name string, opts ...Option) (Float64Histogram, error)
	Int64Histogram(name string, opts ...Option) (Int64Histogram, error)
	Int64Counter(name string, opts ...Option) (Int64Counter, error)
	Int64UpDownCounter(name string, opts ...Option) (Int64UpDownCounter, error)
	Int64ObservableGauge(name string, opts ...Option) (Int64ObservableGauge, error)
}
