package telemetrytest

import (
	"context"
	"sync"

	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// Recorder is an in-memory telemetry pipeline. Spans and log records are
// exported synchronously, so they are visible as soon as the call that
// produced them returns. Metrics are read on demand.
//
// A Recorder is safe for concurrent use.
type Recorder struct {
	spans  *tracetest.InMemoryExporter
	tp     *sdktrace.TracerProvider
	reader *sdkmetric.ManualReader
	mp     *sdkmetric.MeterProvider
	logs   *logStore
	lp     *sdklog.LoggerProvider
}

// Option configures a Recorder.
type Option func(*config)

type config struct {
	res *resource.Resource
}

// WithResource sets the resource of every signal. The default is the empty
// resource, so a test sees only what the code under test sets.
func WithResource(r *resource.Resource) Option {
	return func(c *config) { c.res = r }
}

// NewRecorder returns a Recorder. Call Close when done.
func NewRecorder(opts ...Option) *Recorder {
	c := config{res: resource.Empty()}
	for _, o := range opts {
		o(&c)
	}
	r := &Recorder{
		spans:  tracetest.NewInMemoryExporter(),
		reader: sdkmetric.NewManualReader(),
		logs:   &logStore{},
	}
	r.tp = sdktrace.NewTracerProvider(
		sdktrace.WithResource(c.res),
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
		sdktrace.WithSyncer(r.spans),
	)
	r.mp = sdkmetric.NewMeterProvider(
		sdkmetric.WithResource(c.res),
		sdkmetric.WithReader(r.reader),
	)
	r.lp = sdklog.NewLoggerProvider(
		sdklog.WithResource(c.res),
		sdklog.WithProcessor(sdklog.NewSimpleProcessor(r.logs)),
	)
	return r
}

// TracerProvider returns the provider that feeds Spans.
func (r *Recorder) TracerProvider() *sdktrace.TracerProvider { return r.tp }

// MeterProvider returns the provider that feeds Metrics.
func (r *Recorder) MeterProvider() *sdkmetric.MeterProvider { return r.mp }

// LoggerProvider returns the provider that feeds Logs.
func (r *Recorder) LoggerProvider() *sdklog.LoggerProvider { return r.lp }

// Spans returns the finished spans in end order.
func (r *Recorder) Spans() []sdktrace.ReadOnlySpan { return r.spans.GetSpans().Snapshots() }

// Metrics collects the current metric state. Temporality is cumulative.
func (r *Recorder) Metrics(ctx context.Context) (metricdata.ResourceMetrics, error) {
	var rm metricdata.ResourceMetrics
	err := r.reader.Collect(ctx, &rm)
	return rm, err
}

// Logs returns the emitted log records in emit order.
func (r *Recorder) Logs() []sdklog.Record { return r.logs.snapshot() }

// Reset forgets recorded spans and log records. Metric state stays, because
// cumulative instruments cannot be reset.
func (r *Recorder) Reset() {
	r.spans.Reset()
	r.logs.reset()
}

// Close shuts the providers down.
func (r *Recorder) Close(ctx context.Context) error {
	var first error
	for _, f := range []func(context.Context) error{r.tp.Shutdown, r.mp.Shutdown, r.lp.Shutdown} {
		if err := f(ctx); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// logStore is an sdklog.Exporter that keeps records.
type logStore struct {
	mu   sync.Mutex
	recs []sdklog.Record
}

func (s *logStore) Export(_ context.Context, recs []sdklog.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range recs {
		s.recs = append(s.recs, recs[i].Clone())
	}
	return nil
}

func (s *logStore) Shutdown(context.Context) error   { return nil }
func (s *logStore) ForceFlush(context.Context) error { return nil }

func (s *logStore) snapshot() []sdklog.Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]sdklog.Record, len(s.recs))
	for i := range s.recs {
		out[i] = s.recs[i].Clone()
	}
	return out
}

func (s *logStore) reset() {
	s.mu.Lock()
	s.recs = nil
	s.mu.Unlock()
}
