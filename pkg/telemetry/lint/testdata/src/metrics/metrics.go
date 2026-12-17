package metrics

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/metric"
)

type Metrics struct {
	InstallDuration metric.Float64Histogram // want InstallDuration:`instrument\(omniview.plugin.install.duration, s\)`
	BindingDuration metric.Float64Histogram // want BindingDuration:`instrument\(omniview.binding.duration, ms\)`
	Crashes         metric.Int64Counter     // want Crashes:`instrument\(omniview.plugin.crashes, \)`
	probeDuration   metric.Float64Histogram // want probeDuration:`instrument\(omniview.plugin.health.probe.duration, s\)`
	wailsCalls      metric.Int64Counter     // want wailsCalls:`instrument\(omniview.wails.calls, \)`
}

func New(meter metric.Meter, name string) (*Metrics, error) {
	var m Metrics
	var err error
	if m.InstallDuration, err = meter.Float64Histogram("omniview.plugin.install.duration", metric.WithUnit("s")); err != nil { // want `seconds-default-buckets: histogram "omniview.plugin.install.duration" is in "s"` `registry-mismatch: metric "omniview.plugin.install.duration" has unit "s" but the registry declares "ms"`
		return nil, err
	}
	if m.BindingDuration, err = meter.Float64Histogram("omniview.binding.duration", metric.WithUnit("ms"),
		metric.WithExplicitBucketBoundaries(1, 2, 5, 10, 25, 50, 100, 250, 500, 1000, 2500, 5000)); err != nil {
		return nil, err
	}
	if m.Crashes, err = meter.Int64Counter("omniview.plugin.crashes"); err != nil {
		return nil, err
	}
	if m.probeDuration, err = meter.Float64Histogram("omniview.plugin.health.probe.duration", metric.WithUnit("s"), // want `bucket-unit-mismatch: histogram "omniview.plugin.health.probe.duration" is in seconds but its largest bucket is 1000` `undeclared-metric`
		metric.WithExplicitBucketBoundaries(5, 10, 100, 1000)); err != nil {
		return nil, err
	}
	if m.wailsCalls, err = meter.Int64Counter("omniview.wails.calls"); err != nil { // want `undeclared-metric` `dead-instrument: instrument "omniview.wails.calls" \(held in wailsCalls\) is created but never recorded`
		return nil, err
	}
	_, _ = meter.Float64Histogram("omniview.request.latency_ms", metric.WithUnit("s"), metric.WithExplicitBucketBoundaries(0.1, 1))   // want `name-unit: metric "omniview.request.latency_ms" name implies unit "ms" but metric.WithUnit\("s"\) is set` `undeclared-metric`
	_, _ = meter.Int64Histogram("omniview.heap_bytes", metric.WithUnit("By"))                                                         // want `name-unit: metric "omniview.heap_bytes" repeats its unit` `undeclared-metric`
	_, _ = meter.Float64Histogram("omniview.queue.wait.duration")                                                                     // want `missing-unit: histogram "omniview.queue.wait.duration" has no metric.WithUnit` `undeclared-metric`
	_, _ = meter.Float64Histogram("omniview.frame.duration", metric.WithUnit("ms"), metric.WithExplicitBucketBoundaries(0.5, 1, 2.5)) // want `bucket-unit-mismatch: histogram "omniview.frame.duration" is in ms but its largest bucket is 2.5` `undeclared-metric`
	_, _ = meter.Int64Counter(name)                                                                                                   // want `variable-name: metric name is not a constant`
	local, _ := meter.Int64UpDownCounter("omniview.local.active")                                                                     // want `undeclared-metric` `dead-instrument: instrument "omniview.local.active" \(held in local\)`
	_ = local
	unobserved, _ = meter.Int64ObservableGauge("omniview.unobserved") // want `undeclared-metric` `dead-instrument: observable instrument "omniview.unobserved" is never registered`
	observed, _ = meter.Int64ObservableGauge("omniview.observed")     // want `undeclared-metric`
	register(observed)
	return &m, nil
}

var unobserved, observed metric.Int64ObservableGauge // want unobserved:`instrument\(omniview.unobserved, \)` observed:`instrument\(omniview.observed, \)`

func register(metric.Int64ObservableGauge) {}

func (m *Metrics) Observe(ctx context.Context, start time.Time) {
	d := time.Since(start)
	m.BindingDuration.Record(ctx, d.Seconds())               // want `unit-conversion: value recorded into "omniview.binding.duration" \(unit "ms"\) is a duration in "s"`
	m.BindingDuration.Record(ctx, float64(d.Milliseconds())) // ok
	m.BindingDuration.Record(ctx, float64(d))                // want `unit-conversion: .* is a duration in "ns"`
	m.InstallDuration.Record(ctx, d.Seconds())               // ok: unit s
	m.probeDuration.Record(ctx, float64(d.Milliseconds()))   // want `unit-conversion: .*"omniview.plugin.health.probe.duration" \(unit "s"\) is a duration in "ms"`
	m.Crashes.Add(ctx, 1)
}
