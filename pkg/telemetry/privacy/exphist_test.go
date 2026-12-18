package privacy_test

import (
	"context"
	"math"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/privacy"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/registry"
)

const expRegistry = `
version: 1
attributes:
  omniview.span.operation: {type: string, values_from: spans, class: technical, owner: core}
  omniview.outcome: {type: enum, values: [success, error], class: technical, owner: core}
spans:
  resource.list: {owner: core, expires: never, attributes: []}
metrics:
  omniview.startup.phase.duration:
    {instrument: histogram, unit: ms, aggregation: exponential, owner: core, expires: never,
     attributes: [omniview.span.operation]}
  omniview.binding.duration:
    {instrument: histogram, unit: ms, buckets: [1, 10], owner: core, expires: never, attributes: [omniview.outcome]}
`

// recordExp records each series under its own extra attribute, which the
// policy drops, so the exporter has to merge the series' points.
func recordExp(t *testing.T, series map[string][]float64) *metricdata.ResourceMetrics {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	expView := sdkmetric.NewView(sdkmetric.Instrument{Kind: sdkmetric.InstrumentKindHistogram}, sdkmetric.Stream{
		Aggregation: sdkmetric.AggregationBase2ExponentialHistogram{MaxSize: 160, MaxScale: 20},
	})
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader), sdkmetric.WithView(expView))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	m := mp.Meter("omniview.test")
	ctx := context.Background()
	for _, name := range []string{"omniview.startup.phase.duration", "omniview.binding.duration"} {
		h, err := m.Float64Histogram(name)
		if err != nil {
			t.Fatal(err)
		}
		for key, vs := range series {
			for _, v := range vs {
				h.Record(ctx, v, metric.WithAttributes(
					attribute.String("omniview.span.operation", "resource.list"),
					attribute.String("series", key),
				))
			}
		}
	}
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &rm); err != nil {
		t.Fatal(err)
	}
	return &rm
}

func exportExp(t *testing.T, rm *metricdata.ResourceMetrics) (metricdata.ResourceMetrics, *dropCounter) {
	t.Helper()
	r, err := registry.Parse([]byte(expRegistry))
	if err != nil {
		t.Fatal(err)
	}
	sink := &metricSink{}
	drops := &dropCounter{}
	exp := privacy.NewPolicyMetricExporter(sink, privacy.ExporterOptions{
		Policy: r.Policy(), Destination: privacy.DestUpload, Level: privacy.LevelAll, OnDrop: drops.add,
	})
	if err = exp.Export(context.Background(), rm); err != nil {
		t.Fatal(err)
	}
	if len(sink.got) != 1 {
		t.Fatalf("exports = %d, want 1", len(sink.got))
	}
	return sink.got[0], drops
}

// bucketIndex is the OpenTelemetry base-2 bucket of v > 0 at scale s: the
// bucket i covers (2^(i/2^s), 2^((i+1)/2^s)].
func bucketIndex(v float64, s int32) int32 {
	return int32(math.Ceil(math.Log2(v)*math.Exp2(float64(s)))) - 1
}

func checkExpPoint(t *testing.T, p metricdata.ExponentialHistogramDataPoint[float64], values []float64) {
	t.Helper()
	if p.Count != uint64(len(values)) {
		t.Errorf("count = %d, want %d", p.Count, len(values))
	}
	want := map[int32]uint64{}
	sum, lo, hi := 0.0, math.Inf(1), math.Inf(-1)
	for _, v := range values {
		want[bucketIndex(v, p.Scale)]++
		sum += v
		lo, hi = min(lo, v), max(hi, v)
	}
	if math.Abs(p.Sum-sum) > 1e-12*math.Abs(sum) {
		t.Errorf("sum = %v, want %v", p.Sum, sum)
	}
	if v, _ := p.Min.Value(); v != lo {
		t.Errorf("min = %v, want %v", v, lo)
	}
	if v, _ := p.Max.Value(); v != hi {
		t.Errorf("max = %v, want %v", v, hi)
	}
	if n := len(p.PositiveBucket.Counts); n > 160 {
		t.Errorf("merged point has %d buckets", n)
	}
	got := map[int32]uint64{}
	for i, c := range p.PositiveBucket.Counts {
		if c != 0 {
			got[p.PositiveBucket.Offset+int32(i)] += c
		}
	}
	if len(got) != len(want) {
		t.Fatalf("scale %d buckets = %v, want %v", p.Scale, got, want)
	}
	for i, c := range want {
		if got[i] != c {
			t.Errorf("scale %d bucket %d = %d, want %d (all %v)", p.Scale, i, got[i], c, got)
		}
	}
}

func TestPolicyMetricExporterMergesExponentialHistogramsAcrossScales(t *testing.T) {
	narrow := []float64{10, 10.5, 11, 11.2}   // a fine scale
	wide := []float64{0.5, 3, 250, 4000, 9e4} // a coarse one
	rm := recordExp(t, map[string][]float64{"narrow": narrow, "wide": wide})
	scales := map[int32]bool{}
	in, _ := metricByName(*rm, "omniview.startup.phase.duration")
	inHist, ok := in.Data.(metricdata.ExponentialHistogram[float64])
	if !ok {
		t.Fatalf("input data is %T", in.Data)
	}
	for _, p := range inHist.DataPoints {
		scales[p.Scale] = true
	}
	if len(scales) != 2 {
		t.Fatalf("input scales %v: the series should be recorded at two scales", scales)
	}
	got, _ := exportExp(t, rm)

	m, found := metricByName(got, "omniview.startup.phase.duration")
	if !found {
		t.Fatal("exponential histogram declared exponential was dropped")
	}
	h, ok := m.Data.(metricdata.ExponentialHistogram[float64])
	if !ok {
		t.Fatalf("data is %T", m.Data)
	}
	if len(h.DataPoints) != 1 {
		t.Fatalf("points = %d, want the two series merged into 1", len(h.DataPoints))
	}
	p := h.DataPoints[0]
	if v, has := p.Attributes.Value("omniview.span.operation"); !has || v.AsString() != "resource.list" {
		t.Errorf("attributes = %v", p.Attributes.ToSlice())
	}
	checkExpPoint(t, p, append(append([]float64{}, narrow...), wide...))
}

func TestPolicyMetricExporterLowersTheScaleToFitAMerge(t *testing.T) {
	// Each series alone fits at a high scale; together they span 1e-3..1e9
	// and must be merged at a scale that keeps 160 buckets or fewer.
	rm := recordExp(t, map[string][]float64{"a": {1e-3, 2e-3}, "b": {1e9, 1.5e9}})
	got, _ := exportExp(t, rm)
	m, _ := metricByName(got, "omniview.startup.phase.duration")
	h, ok := m.Data.(metricdata.ExponentialHistogram[float64])
	if !ok || len(h.DataPoints) != 1 {
		t.Fatalf("data = %+v", m.Data)
	}
	checkExpPoint(t, h.DataPoints[0], []float64{1e-3, 2e-3, 1e9, 1.5e9})
}

func TestPolicyMetricExporterDropsUndeclaredExponentialAndSpanValues(t *testing.T) {
	rm := recordExp(t, map[string][]float64{"a": {5}})
	got, drops := exportExp(t, rm)
	if _, ok := metricByName(got, "omniview.binding.duration"); ok {
		t.Error("an exponential histogram declared with buckets was uploaded")
	}
	if drops.m[privacy.DropInvalidValue] == 0 {
		t.Errorf("drops = %v", drops.m)
	}

	// A span.operation value that is not a declared span name is dropped.
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	c, _ := mp.Meter("t").Int64Counter("omniview.startup.phase.duration")
	c.Add(context.Background(), 1, metric.WithAttributes(attribute.String("omniview.span.operation", "/home/alice")))
	var rm2 metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm2); err != nil {
		t.Fatal(err)
	}
	r, _ := registry.Parse([]byte(expRegistry))
	sink := &metricSink{}
	exp := privacy.NewPolicyMetricExporter(sink, privacy.ExporterOptions{
		Policy: r.Policy(), Destination: privacy.DestUpload, Level: privacy.LevelAll,
	})
	if err := exp.Export(context.Background(), &rm2); err != nil {
		t.Fatal(err)
	}
	m, _ := metricByName(sink.got[0], "omniview.startup.phase.duration")
	sum, ok := m.Data.(metricdata.Sum[int64])
	if !ok || len(sum.DataPoints) != 1 {
		t.Fatalf("data = %+v", m.Data)
	}
	if n := sum.DataPoints[0].Attributes.Len(); n != 0 {
		t.Errorf("an undeclared span name was kept (%d attributes)", n)
	}
}

// exportPoints sends hand-built exponential histogram points of
// omniview.startup.phase.duration through the upload policy.
func exportPoints(t *testing.T, regText string,
	points ...metricdata.ExponentialHistogramDataPoint[float64]) metricdata.Metrics {
	t.Helper()
	rm := &metricdata.ResourceMetrics{ScopeMetrics: []metricdata.ScopeMetrics{{Metrics: []metricdata.Metrics{{
		Name: "omniview.startup.phase.duration", Unit: "ms",
		Data: metricdata.ExponentialHistogram[float64]{Temporality: metricdata.CumulativeTemporality, DataPoints: points},
	}}}}}
	r, err := registry.Parse([]byte(regText))
	if err != nil {
		t.Fatal(err)
	}
	sink := &metricSink{}
	exp := privacy.NewPolicyMetricExporter(sink, privacy.ExporterOptions{
		Policy: r.Policy(), Destination: privacy.DestUpload, Level: privacy.LevelAll,
	})
	if err = exp.Export(context.Background(), rm); err != nil {
		t.Fatal(err)
	}
	m, ok := metricByName(sink.got[0], "omniview.startup.phase.duration")
	if !ok {
		t.Fatal("the histogram was dropped")
	}
	return m
}

func expPoint(series string, scale, offset int32, counts []uint64) metricdata.ExponentialHistogramDataPoint[float64] {
	var n uint64
	for _, c := range counts {
		n += c
	}
	return metricdata.ExponentialHistogramDataPoint[float64]{
		Attributes: attribute.NewSet(
			attribute.String("omniview.span.operation", "resource.list"),
			attribute.String("series", series),
		),
		Count: n, Scale: scale,
		PositiveBucket: metricdata.ExponentialBucket{Offset: offset, Counts: counts},
	}
}

// onlyPoint returns the one exported point and checks it holds count values
// within the bucket limit.
func onlyPoint(t *testing.T, m metricdata.Metrics, count uint64) metricdata.ExponentialHistogramDataPoint[float64] {
	t.Helper()
	h, ok := m.Data.(metricdata.ExponentialHistogram[float64])
	if !ok || len(h.DataPoints) != 1 {
		t.Fatalf("data = %+v", m.Data)
	}
	p := h.DataPoints[0]
	if n := len(p.PositiveBucket.Counts); n > 160 {
		t.Fatalf("point has %d buckets at scale %d", n, p.Scale)
	}
	var sum uint64
	for _, c := range p.PositiveBucket.Counts {
		sum += c
	}
	if sum != count || p.Count != count {
		t.Fatalf("bucket total %d, count %d, want %d", sum, p.Count, count)
	}
	return p
}

func TestPolicyMetricExporterHoldsASinglePointToTheBucketLimit(t *testing.T) {
	// A view may allow more than 160 buckets: values 1 and 2 at scale 8 take
	// bucket indexes -1 and 255, 257 buckets apart.
	counts := make([]uint64, 257)
	counts[0], counts[256] = 1, 1
	p := onlyPoint(t, exportPoints(t, expRegistry, expPoint("a", 8, -1, counts)), 2)
	if p.Scale >= 8 {
		t.Fatalf("scale stayed at %d", p.Scale)
	}
	got := map[int32]uint64{}
	for i, c := range p.PositiveBucket.Counts {
		if c != 0 {
			got[p.PositiveBucket.Offset+int32(i)] = c
		}
	}
	d := 8 - p.Scale
	if got[int32(-1)>>d] != 1 || got[int32(255)>>d] != 1 {
		t.Fatalf("scale %d buckets = %v", p.Scale, got)
	}
}

func TestPolicyMetricExporterMergesIndexesFarApart(t *testing.T) {
	// The smallest and largest finite values keep scale 20 as single-value
	// series; their index range does not fit an int32 difference.
	p := onlyPoint(t, exportPoints(t, expRegistry,
		expPoint("a", 20, -1126170625, []uint64{1}),
		expPoint("b", 20, 1073741823, []uint64{1}),
	), 2)
	if p.Scale >= 20 {
		t.Fatalf("scale stayed at %d", p.Scale)
	}
}

func TestPolicyCoreDropsASpanNameTruncatedOutOfTheDeclaredSet(t *testing.T) {
	const truncating = `
version: 1
attributes:
  omniview.span.operation: {type: string, values_from: spans, max_len: 3, class: technical, owner: core}
spans:
  resource.list: {owner: core, expires: never, attributes: []}
metrics:
  omniview.startup.phase.duration:
    {instrument: histogram, unit: ms, aggregation: exponential, owner: core, expires: never,
     attributes: [omniview.span.operation]}
`
	p := onlyPoint(t, exportPoints(t, truncating, expPoint("a", 0, 1, []uint64{1})), 1)
	if v, has := p.Attributes.Value("omniview.span.operation"); has {
		t.Fatalf("truncated span name %q was kept", v.AsString())
	}
}
