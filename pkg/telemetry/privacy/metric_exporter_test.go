package privacy_test

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdkresource "go.opentelemetry.io/otel/sdk/resource"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/privacy"
)

type metricSink struct{ got []metricdata.ResourceMetrics }

func (s *metricSink) Temporality(k sdkmetric.InstrumentKind) metricdata.Temporality {
	return sdkmetric.DefaultTemporalitySelector(k)
}

func (s *metricSink) Aggregation(k sdkmetric.InstrumentKind) sdkmetric.Aggregation {
	return sdkmetric.DefaultAggregationSelector(k)
}

func (s *metricSink) Export(_ context.Context, rm *metricdata.ResourceMetrics) error {
	s.got = append(s.got, *rm)
	return nil
}
func (s *metricSink) ForceFlush(context.Context) error { return nil }
func (s *metricSink) Shutdown(context.Context) error   { return nil }

func testResource() *sdkresource.Resource {
	return sdkresource.NewWithAttributes("",
		attribute.String("service.name", "omniview"),
		attribute.String("host.name", "alices-macbook"),
		attribute.String("omniview.install.id", "3f2a9c1e-7b4d-4e8a-9f00-123456789abc"),
		attribute.String("omniview.session.id", "5d1c9f2e-0b4d-4e8a-9f00-123456789abc"),
	)
}

// collect records one batch of instruments and returns what a reader collected.
func collect(t *testing.T) *metricdata.ResourceMetrics {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader), sdkmetric.WithResource(testResource()))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	m := mp.Meter("omniview.test", metric.WithInstrumentationAttributes(attribute.String("scope.secret", "x")))
	ctx := context.Background()

	stalls, _ := m.Int64Counter("omniview.stall.count")
	for _, extra := range []string{"a", "b", "c"} {
		stalls.Add(ctx, 1, metric.WithAttributes(
			attribute.String("omniview.stall.source", "ipc"),
			attribute.String("omniview.duration_bucket", "50-100ms"),
			attribute.String("random.key", extra),
		))
	}
	binding, _ := m.Float64Histogram("omniview.binding.duration")
	for i, v := range []float64{3, 40} {
		binding.Record(ctx, v, metric.WithAttributes(
			attribute.String("omniview.op.domain", "resource"),
			attribute.String("omniview.outcome", "success"),
			attribute.String("omniview.install.id", "3f2a9c1e"),
			attribute.Int("random.n", i),
		))
	}
	undeclared, _ := m.Int64Counter("kubernetes.pods.listed")
	undeclared.Add(ctx, 1)

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &rm); err != nil {
		t.Fatal(err)
	}
	return &rm
}

func metricByName(rm metricdata.ResourceMetrics, name string) (metricdata.Metrics, bool) {
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name == name {
				return m, true
			}
		}
	}
	return metricdata.Metrics{}, false
}

func TestPolicyMetricExporterUpload(t *testing.T) {
	sink := &metricSink{}
	drops := &dropCounter{}
	exp := privacy.NewPolicyMetricExporter(sink, privacy.ExporterOptions{
		Policy: starterPolicy(t), Destination: privacy.DestUpload, Level: privacy.LevelAll, OnDrop: drops.add,
	})
	rm := collect(t)
	if err := exp.Export(context.Background(), rm); err != nil {
		t.Fatal(err)
	}
	if len(sink.got) != 1 {
		t.Fatalf("exports = %d, want 1", len(sink.got))
	}
	got := sink.got[0]

	res := attrMap(got.Resource.Attributes())
	for _, k := range []string{"host.name", "omniview.install.id", "omniview.session.id"} {
		if _, ok := res[k]; ok {
			t.Errorf("resource kept %s on upload", k)
		}
	}
	if _, ok := res["service.name"]; !ok {
		t.Error("resource lost service.name")
	}
	if n := got.ScopeMetrics[0].Scope.Attributes.Len(); n != 0 {
		t.Errorf("scope kept %d attributes", n)
	}
	if _, ok := metricByName(got, "kubernetes.pods.listed"); ok {
		t.Error("undeclared metric uploaded")
	}

	checkUploadedStalls(t, got)
	checkUploadedHistogram(t, got)
	checkInputUntouched(t, rm)

	st := exp.Stats()
	if st.MetricsUndeclared != 1 || st.MetricsOut != 2 {
		t.Errorf("stats = %+v", st)
	}
	if drops.m[privacy.DropPseudonymousAttribute] == 0 {
		t.Errorf("no pseudonymous drops counted: %v", drops.m)
	}
}

func checkUploadedStalls(t *testing.T, got metricdata.ResourceMetrics) {
	t.Helper()
	stalls, ok := metricByName(got, "omniview.stall.count")
	if !ok {
		t.Fatal("omniview.stall.count missing")
	}
	sum, ok := stalls.Data.(metricdata.Sum[int64])
	if !ok {
		t.Fatalf("stall data is %T", stalls.Data)
	}
	if len(sum.DataPoints) != 1 || sum.DataPoints[0].Value != 3 {
		t.Fatalf("stall points = %+v, want one point of 3", sum.DataPoints)
	}
	if sum.DataPoints[0].Attributes.HasValue("random.key") {
		t.Error("undeclared key kept on a metric point")
	}
}

func checkUploadedHistogram(t *testing.T, got metricdata.ResourceMetrics) {
	t.Helper()
	binding, _ := metricByName(got, "omniview.binding.duration")
	hist, ok := binding.Data.(metricdata.Histogram[float64])
	if !ok || len(hist.DataPoints) != 1 {
		t.Fatalf("histogram = %+v, want 1 merged point", binding.Data)
	}
	p := hist.DataPoints[0]
	if p.Count != 2 || p.Sum != 43 {
		t.Errorf("merged histogram count=%d sum=%v, want 2 and 43", p.Count, p.Sum)
	}
	if p.Attributes.HasValue("omniview.install.id") {
		t.Fatal("install id reached an uploaded metric")
	}
	if mn, _ := p.Min.Value(); mn != 3 {
		t.Errorf("min = %v, want 3", mn)
	}
	if mx, _ := p.Max.Value(); mx != 40 {
		t.Errorf("max = %v, want 40", mx)
	}
}

// checkInputUntouched shows the reader's own data was not changed.
func checkInputUntouched(t *testing.T, rm *metricdata.ResourceMetrics) {
	t.Helper()
	orig, _ := metricByName(*rm, "omniview.stall.count")
	sum, ok := orig.Data.(metricdata.Sum[int64])
	if !ok || len(sum.DataPoints) != 3 {
		t.Errorf("input changed: %+v, want 3 stall points", orig.Data)
	}
	if !rm.Resource.Set().HasValue("host.name") {
		t.Error("input resource changed")
	}
}

func TestPolicyMetricExporterLevels(t *testing.T) {
	cases := []struct {
		dest  privacy.Destination
		level privacy.Level
		want  bool
	}{
		{privacy.DestUpload, privacy.LevelError, false},
		{privacy.DestUpload, privacy.LevelAll, true},
		{privacy.DestLocal, privacy.LevelOff, false},
		{privacy.DestLocal, privacy.LevelLocal, true},
		{privacy.DestBundle, privacy.LevelOff, true},
	}
	for _, c := range cases {
		sink := &metricSink{}
		exp := privacy.NewPolicyMetricExporter(sink, privacy.ExporterOptions{
			Policy: starterPolicy(t), Destination: c.dest, Level: c.level,
		})
		if err := exp.Export(context.Background(), collect(t)); err != nil {
			t.Fatal(err)
		}
		if got := len(sink.got) == 1; got != c.want {
			t.Errorf("dest %d level %s: exported=%v, want %v", c.dest, c.level, got, c.want)
		}
	}
}

func TestPolicyMetricExporterLocalKeepsPseudonymousResource(t *testing.T) {
	sink := &metricSink{}
	exp := privacy.NewPolicyMetricExporter(sink, privacy.ExporterOptions{
		Policy: starterPolicy(t), Destination: privacy.DestLocal, Level: privacy.LevelLocal,
	})
	if err := exp.Export(context.Background(), collect(t)); err != nil {
		t.Fatal(err)
	}
	res := attrMap(sink.got[0].Resource.Attributes())
	if _, ok := res["omniview.install.id"]; !ok {
		t.Error("local store lost the install id")
	}
	if _, ok := res["host.name"]; ok {
		t.Error("forbidden host.name kept locally")
	}
}

// Two meters that differ only in their scope attributes become one scope once
// filtered; their points must merge rather than be sent twice.
func TestPolicyMetricExporterMergesScopesThatFilterAlike(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	ctx := context.Background()
	for _, v := range []string{"a", "b"} {
		m := mp.Meter("omniview.test", metric.WithInstrumentationAttributes(attribute.String("scope.secret", v)))
		c, _ := m.Int64Counter("omniview.stall.count")
		c.Add(ctx, 2, metric.WithAttributes(attribute.String("omniview.stall.source", "ipc")))
	}
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &rm); err != nil {
		t.Fatal(err)
	}
	if len(rm.ScopeMetrics) != 2 {
		t.Fatalf("setup: %d scopes, want 2", len(rm.ScopeMetrics))
	}
	sink := &metricSink{}
	exp := privacy.NewPolicyMetricExporter(sink, privacy.ExporterOptions{
		Policy: starterPolicy(t), Destination: privacy.DestUpload, Level: privacy.LevelAll,
	})
	if err := exp.Export(ctx, &rm); err != nil {
		t.Fatal(err)
	}
	got := sink.got[0]
	if len(got.ScopeMetrics) != 1 || len(got.ScopeMetrics[0].Metrics) != 1 {
		t.Fatalf("scopes = %+v, want one scope with one metric", got.ScopeMetrics)
	}
	sum, ok := got.ScopeMetrics[0].Metrics[0].Data.(metricdata.Sum[int64])
	if !ok || len(sum.DataPoints) != 1 || sum.DataPoints[0].Value != 4 {
		t.Fatalf("points = %+v, want one point of 4", got.ScopeMetrics[0].Metrics[0].Data)
	}
	for _, sm := range rm.ScopeMetrics {
		in, isSum := sm.Metrics[0].Data.(metricdata.Sum[int64])
		if !isSum || len(in.DataPoints) != 1 {
			t.Fatalf("input changed: %+v", sm.Metrics[0].Data)
		}
	}
}
