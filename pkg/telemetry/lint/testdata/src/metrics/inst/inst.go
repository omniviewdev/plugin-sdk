// Package inst holds exported instruments; package user records into them.
package inst

import "go.opentelemetry.io/otel/metric"

var LoadDuration metric.Float64Histogram // want LoadDuration:`instrument\(omniview.binding.duration, ms\)`

func Init(meter metric.Meter) {
	LoadDuration, _ = meter.Float64Histogram("omniview.binding.duration", metric.WithUnit("ms"),
		metric.WithExplicitBucketBoundaries(1, 2, 5, 10, 25, 50, 100, 250, 500, 1000, 2500, 5000))
}
