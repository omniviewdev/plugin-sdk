package privacy

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/instrumentation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/registry"
)

// PolicyMetricExporter wraps an sdkmetric.Exporter and enforces the registry
// and the consent level on every collection before it reaches the wrapped
// exporter:
//
//   - metrics whose name is not declared are dropped;
//   - data point attributes not declared for that metric are dropped, as are
//     forbidden keys, local-class keys (except refs in a bundle) and, on
//     upload, pseudonymous keys: install and session ids never go on metrics;
//   - points that become equal once attributes are removed are merged (sums
//     added, histogram buckets added, the latest gauge kept), so the wrapped
//     exporter never sees two series with one identity;
//   - exponential histograms are kept only for metrics the registry declares
//     with aggregation: exponential; points are merged at the coarser of
//     their scales. Other exponential histograms and summaries are dropped;
//   - exemplars keep their trace and span ids but lose their attributes;
//   - the resource and the scope are filtered as for spans;
//   - on upload only level all exports; locally nothing is kept at off.
//
// It never changes the ResourceMetrics it is given: the reader reuses it.
type PolicyMetricExporter struct {
	policyCore
	next sdkmetric.Exporter
}

var _ sdkmetric.Exporter = (*PolicyMetricExporter)(nil)

// NewPolicyMetricExporter wraps next. opts.Policy is required; SlowThreshold
// is ignored.
func NewPolicyMetricExporter(next sdkmetric.Exporter, opts ExporterOptions) *PolicyMetricExporter {
	e := &PolicyMetricExporter{next: next}
	e.init(opts)
	e.noPseudonymous = e.dest == DestUpload
	return e
}

// Temporality returns the wrapped exporter's temporality.
func (e *PolicyMetricExporter) Temporality(k sdkmetric.InstrumentKind) metricdata.Temporality {
	return e.next.Temporality(k)
}

// Aggregation returns the wrapped exporter's aggregation.
func (e *PolicyMetricExporter) Aggregation(k sdkmetric.InstrumentKind) sdkmetric.Aggregation {
	return e.next.Aggregation(k)
}

// ForceFlush flushes the wrapped exporter.
func (e *PolicyMetricExporter) ForceFlush(ctx context.Context) error { return e.next.ForceFlush(ctx) }

// Shutdown shuts down the wrapped exporter.
func (e *PolicyMetricExporter) Shutdown(ctx context.Context) error { return e.next.Shutdown(ctx) }

// Export filters rm and forwards what is left. Nothing is forwarded when no
// metric survives.
func (e *PolicyMetricExporter) Export(ctx context.Context, rm *metricdata.ResourceMetrics) error {
	n := 0
	for _, sm := range rm.ScopeMetrics {
		n += len(sm.Metrics)
	}
	e.metricsIn.Add(int64(n))
	if !e.allowed() {
		e.drop(DropConsent, &e.metricsConsent, n)
		return nil
	}

	out := metricdata.ResourceMetrics{Resource: e.filterResource(rm.Resource)}
	kept := 0
	for _, g := range e.groupScopes(rm.ScopeMetrics) {
		fsm := metricdata.ScopeMetrics{Scope: g.scope}
		for _, m := range g.metrics {
			if !e.pol.Declared(registry.SignalMetric, m.Name) {
				e.drop(DropUndeclaredMetric, &e.metricsUndeclared, 1)
				continue
			}
			data, ok := e.filterData(m.Name, m.Data)
			if !ok {
				e.drop(DropInvalidValue, &e.metricsInvalid, 1)
				continue
			}
			fsm.Metrics = append(fsm.Metrics, metricdata.Metrics{
				Name: m.Name, Description: m.Description, Unit: m.Unit, Data: data,
			})
		}
		if len(fsm.Metrics) > 0 {
			kept += len(fsm.Metrics)
			out.ScopeMetrics = append(out.ScopeMetrics, fsm)
		}
	}
	if kept == 0 {
		return nil
	}
	e.metricsOut.Add(int64(kept))
	return e.next.Export(ctx, &out)
}

// allowed applies the consent level: upload needs all, the local store
// anything but off, and a bundle is the person's own choice.
func (e *PolicyMetricExporter) allowed() bool {
	switch e.dest {
	case DestUpload:
		return e.Level() == LevelAll
	case DestLocal:
		return e.Level() != LevelOff
	case DestBundle:
		return true
	default:
		return false
	}
}

// scopeGroup is the metrics of every input scope that is the same once its
// attributes are removed.
type scopeGroup struct {
	scope   instrumentation.Scope
	metrics []metricdata.Metrics
}

type scopeKey struct{ name, version, schemaURL string }

// groupScopes joins the scopes that filtering makes identical, and within
// them the metrics with the same name and compatible data, so the points
// they share are merged instead of sent twice. The input is not changed.
func (e *PolicyMetricExporter) groupScopes(in []metricdata.ScopeMetrics) []scopeGroup {
	var groups []scopeGroup
	at := map[scopeKey]int{}
	for _, sm := range in {
		sc := e.filterScope(sm.Scope)
		k := scopeKey{sc.Name, sc.Version, sc.SchemaURL}
		i, ok := at[k]
		if !ok {
			i = len(groups)
			at[k] = i
			groups = append(groups, scopeGroup{scope: sc})
		}
		g := &groups[i]
	next:
		for _, m := range sm.Metrics {
			for j := range g.metrics {
				if g.metrics[j].Name != m.Name {
					continue
				}
				if data, joinedOK := concatData(g.metrics[j].Data, m.Data); joinedOK {
					g.metrics[j].Data = data
					continue next
				}
			}
			g.metrics = append(g.metrics, m)
		}
	}
	return groups
}

// concatData joins the points of two aggregations of the same kind and
// temporality into a new aggregation; ok is false when they cannot be joined.
func concatData(a, b metricdata.Aggregation) (metricdata.Aggregation, bool) {
	switch x := a.(type) {
	case metricdata.Sum[int64]:
		return concatSum(x, b)
	case metricdata.Sum[float64]:
		return concatSum(x, b)
	case metricdata.Gauge[int64]:
		return concatGauge(x, b)
	case metricdata.Gauge[float64]:
		return concatGauge(x, b)
	case metricdata.Histogram[int64]:
		return concatHistogram(x, b)
	case metricdata.Histogram[float64]:
		return concatHistogram(x, b)
	case metricdata.ExponentialHistogram[int64]:
		return concatExpHistogram(x, b)
	case metricdata.ExponentialHistogram[float64]:
		return concatExpHistogram(x, b)
	}
	return nil, false
}

func joined[T any](a, b []T) []T {
	out := make([]T, 0, len(a)+len(b))
	return append(append(out, a...), b...)
}

func concatSum[N int64 | float64](a metricdata.Sum[N], b metricdata.Aggregation) (metricdata.Aggregation, bool) {
	y, ok := b.(metricdata.Sum[N])
	if !ok || y.Temporality != a.Temporality || y.IsMonotonic != a.IsMonotonic {
		return nil, false
	}
	a.DataPoints = joined(a.DataPoints, y.DataPoints)
	return a, true
}

func concatGauge[N int64 | float64](a metricdata.Gauge[N], b metricdata.Aggregation) (metricdata.Aggregation, bool) {
	y, ok := b.(metricdata.Gauge[N])
	if !ok {
		return nil, false
	}
	a.DataPoints = joined(a.DataPoints, y.DataPoints)
	return a, true
}

func concatHistogram[N int64 | float64](
	a metricdata.Histogram[N], b metricdata.Aggregation,
) (metricdata.Aggregation, bool) {
	y, ok := b.(metricdata.Histogram[N])
	if !ok || y.Temporality != a.Temporality {
		return nil, false
	}
	a.DataPoints = joined(a.DataPoints, y.DataPoints)
	return a, true
}

func concatExpHistogram[N int64 | float64](
	a metricdata.ExponentialHistogram[N], b metricdata.Aggregation,
) (metricdata.Aggregation, bool) {
	y, ok := b.(metricdata.ExponentialHistogram[N])
	if !ok || y.Temporality != a.Temporality {
		return nil, false
	}
	a.DataPoints = joined(a.DataPoints, y.DataPoints)
	return a, true
}

func (e *PolicyMetricExporter) filterData(name string, data metricdata.Aggregation) (metricdata.Aggregation, bool) {
	switch d := data.(type) {
	case metricdata.Sum[int64]:
		d.DataPoints = mergePoints(e, name, d.DataPoints, sumPoint[int64])
		return d, true
	case metricdata.Sum[float64]:
		d.DataPoints = mergePoints(e, name, d.DataPoints, sumPoint[float64])
		return d, true
	case metricdata.Gauge[int64]:
		d.DataPoints = mergePoints(e, name, d.DataPoints, gaugePoint[int64])
		return d, true
	case metricdata.Gauge[float64]:
		d.DataPoints = mergePoints(e, name, d.DataPoints, gaugePoint[float64])
		return d, true
	case metricdata.Histogram[int64]:
		d.DataPoints = mergeHistograms(e, name, d.DataPoints)
		return d, true
	case metricdata.Histogram[float64]:
		d.DataPoints = mergeHistograms(e, name, d.DataPoints)
		return d, true
	case metricdata.ExponentialHistogram[int64]:
		if !e.pol.Exponential(name) {
			return nil, false
		}
		d.DataPoints = mergeExpHistograms(e, name, d.DataPoints)
		return d, true
	case metricdata.ExponentialHistogram[float64]:
		if !e.pol.Exponential(name) {
			return nil, false
		}
		d.DataPoints = mergeExpHistograms(e, name, d.DataPoints)
		return d, true
	}
	return nil, false
}

// pointAttrs filters a data point's attribute set.
func (e *policyCore) pointAttrs(name string, set attribute.Set) attribute.Set {
	if set.Len() == 0 {
		return set
	}
	return attribute.NewSet(e.filterAttrs(registry.SignalMetric, name, set.ToSlice())...)
}

// exemplars copies exemplars without their filtered attributes, which the
// registry cannot declare.
func exemplars[N int64 | float64](in []metricdata.Exemplar[N]) []metricdata.Exemplar[N] {
	if len(in) == 0 {
		return nil
	}
	out := make([]metricdata.Exemplar[N], len(in))
	for i, x := range in {
		x.FilteredAttributes = nil
		out[i] = x
	}
	return out
}

// mergePoints filters the attributes of sum and gauge points and merges the
// points that end up with the same attributes.
func mergePoints[N int64 | float64](e *PolicyMetricExporter, name string, in []metricdata.DataPoint[N],
	merge func(into *metricdata.DataPoint[N], p metricdata.DataPoint[N])) []metricdata.DataPoint[N] {
	out := make([]metricdata.DataPoint[N], 0, len(in))
	at := make(map[attribute.Distinct]int, len(in))
	for _, p := range in {
		p.Attributes = e.pointAttrs(name, p.Attributes)
		p.Exemplars = exemplars(p.Exemplars)
		if i, ok := at[p.Attributes.Equivalent()]; ok {
			merge(&out[i], p)
			continue
		}
		at[p.Attributes.Equivalent()] = len(out)
		out = append(out, p)
	}
	return out
}

func sumPoint[N int64 | float64](into *metricdata.DataPoint[N], p metricdata.DataPoint[N]) {
	into.Value += p.Value
	into.StartTime = earliest(into.StartTime, p.StartTime)
	into.Time = latest(into.Time, p.Time)
	into.Exemplars = append(into.Exemplars, p.Exemplars...)
}

func gaugePoint[N int64 | float64](into *metricdata.DataPoint[N], p metricdata.DataPoint[N]) {
	if p.Time.After(into.Time) {
		*into = p
	}
}

// mergeHistograms filters histogram point attributes and adds up the points
// that end up with the same attributes. A point whose bounds differ from the
// first one's cannot be added and is dropped as an invalid value.
func mergeHistograms[N int64 | float64](e *PolicyMetricExporter, name string,
	in []metricdata.HistogramDataPoint[N]) []metricdata.HistogramDataPoint[N] {
	out := make([]metricdata.HistogramDataPoint[N], 0, len(in))
	at := make(map[attribute.Distinct]int, len(in))
	for _, p := range in {
		p.Attributes = e.pointAttrs(name, p.Attributes)
		p.Exemplars = exemplars(p.Exemplars)
		i, ok := at[p.Attributes.Equivalent()]
		if !ok {
			// Own the slices: merging adds into them, and the reader reuses its own.
			p.Bounds = append([]float64(nil), p.Bounds...)
			p.BucketCounts = append([]uint64(nil), p.BucketCounts...)
			at[p.Attributes.Equivalent()] = len(out)
			out = append(out, p)
			continue
		}
		into := &out[i]
		if !equalBounds(into.Bounds, p.Bounds) || len(into.BucketCounts) != len(p.BucketCounts) {
			e.drop(DropInvalidValue, &e.attrsInvalid, 1)
			continue
		}
		for b := range p.BucketCounts {
			into.BucketCounts[b] += p.BucketCounts[b]
		}
		into.Count += p.Count
		into.Sum += p.Sum
		into.Min = minExtrema(into.Min, p.Min)
		into.Max = maxExtrema(into.Max, p.Max)
		into.StartTime = earliest(into.StartTime, p.StartTime)
		into.Time = latest(into.Time, p.Time)
		into.Exemplars = append(into.Exemplars, p.Exemplars...)
	}
	return out
}

func equalBounds(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func minExtrema[N int64 | float64](a, b metricdata.Extrema[N]) metricdata.Extrema[N] {
	av, aok := a.Value()
	bv, bok := b.Value()
	switch {
	case !aok:
		return b
	case !bok || av <= bv:
		return a
	}
	return b
}

func maxExtrema[N int64 | float64](a, b metricdata.Extrema[N]) metricdata.Extrema[N] {
	av, aok := a.Value()
	bv, bok := b.Value()
	switch {
	case !aok:
		return b
	case !bok || av >= bv:
		return a
	}
	return b
}

func earliest(a, b time.Time) time.Time {
	if a.IsZero() || (!b.IsZero() && b.Before(a)) {
		return b
	}
	return a
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
