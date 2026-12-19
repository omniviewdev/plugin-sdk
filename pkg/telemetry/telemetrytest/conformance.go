package telemetrytest

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/registry"
)

// Violation is one place where recorded telemetry breaks the registry.
type Violation struct {
	Signal registry.Signal
	// Name is the span, metric or event name. Empty for resource attributes.
	Name string
	// Key is the attribute key, when the violation concerns one.
	Key    string
	Reason string
}

func (v Violation) String() string {
	var b strings.Builder
	b.WriteString(string(v.Signal))
	if v.Name != "" {
		b.WriteString(" " + v.Name)
	}
	if v.Key != "" {
		b.WriteString(" attribute " + v.Key)
	}
	b.WriteString(": " + v.Reason)
	return b.String()
}

// CheckSpans returns every way spans break reg. It checks the span name,
// each attribute key and enum value, span events and the resource. Spans that
// are not exported (for example unsampled ones) are not special: pass only
// what the exporter would see.
func CheckSpans(spans []sdktrace.ReadOnlySpan, reg *registry.Registry) []Violation {
	pol := reg.Policy()
	c := checker{reg: reg, pol: pol}
	seenRes := map[*resource.Resource]bool{}
	for _, s := range spans {
		name := s.Name()
		if r := s.Resource(); r != nil && !seenRes[r] {
			seenRes[r] = true
			c.attrs(registry.SignalResource, "", r.Attributes())
		}
		if !pol.Declared(registry.SignalSpan, name) {
			c.add(registry.SignalSpan, name, "", "span is not declared in the registry")
			continue
		}
		c.attrs(registry.SignalSpan, name, s.Attributes())
		for _, ev := range s.Events() {
			switch {
			case ev.Name == "exception":
				// The exporter filters exception events itself.
			case !pol.Declared(registry.SignalEvent, ev.Name):
				c.add(registry.SignalEvent, ev.Name, "", "span event is not declared in the registry")
			default:
				c.attrs(registry.SignalEvent, ev.Name, ev.Attributes)
			}
		}
	}
	return c.out
}

// CheckMetrics returns every way rm breaks reg. It checks the metric name,
// instrument kind, unit, explicit bucket bounds, attribute keys and enum
// values, and the resource.
func CheckMetrics(rm metricdata.ResourceMetrics, reg *registry.Registry) []Violation {
	pol := reg.Policy()
	c := checker{reg: reg, pol: pol}
	if rm.Resource != nil {
		c.attrs(registry.SignalResource, "", rm.Resource.Attributes())
	}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			c.metric(m)
		}
	}
	return c.out
}

// CheckLogs returns every way recs break reg. A record with an event name must
// name a declared event and carry only its attributes. A record without one
// is a plain log line and must not carry a forbidden key.
func CheckLogs(recs []sdklog.Record, reg *registry.Registry) []Violation {
	pol := reg.Policy()
	c := checker{reg: reg, pol: pol}
	for i := range recs {
		r := &recs[i]
		var kvs []attribute.KeyValue
		r.WalkAttributes(func(kv attribute.KeyValue) bool {
			kvs = append(kvs, kv)
			return true
		})
		if en := r.EventName(); en != "" {
			if !pol.Declared(registry.SignalEvent, en) {
				c.add(registry.SignalEvent, en, "", "event is not declared in the registry")
				continue
			}
			c.attrs(registry.SignalEvent, en, kvs)
			continue
		}
		for _, kv := range kvs {
			if pol.Forbidden(string(kv.Key)) {
				c.add(registry.SignalEvent, "", string(kv.Key), "key is forbidden")
			}
		}
	}
	return c.out
}

type checker struct {
	reg *registry.Registry
	pol *registry.Policy
	out []Violation
	dup map[Violation]bool
}

func (c *checker) add(sig registry.Signal, name, key, reason string) {
	v := Violation{Signal: sig, Name: name, Key: key, Reason: reason}
	if c.dup == nil {
		c.dup = map[Violation]bool{}
	}
	if c.dup[v] {
		return
	}
	c.dup[v] = true
	c.out = append(c.out, v)
}

func (c *checker) attrs(sig registry.Signal, name string, kvs []attribute.KeyValue) {
	for _, kv := range kvs {
		k := string(kv.Key)
		switch {
		case c.pol.Forbidden(k):
			c.add(sig, name, k, "key is forbidden")
			continue
		case !c.pol.Allowed(sig, name, k):
			c.add(sig, name, k, "key is not declared for this "+string(sig))
			continue
		}
		a, ok := c.pol.Attribute(k)
		if !ok {
			c.add(sig, name, k, "key is not in the attribute table")
			continue
		}
		if sig == registry.SignalResource {
			continue
		}
		c.value(sig, name, k, a, kv.Value)
	}
}

func (c *checker) value(sig registry.Signal, name, k string, a *registry.Attribute, v attribute.Value) {
	switch a.Type {
	case registry.TypeDouble:
		if t := v.Type(); t != attribute.FLOAT64 && t != attribute.INT64 {
			c.add(sig, name, k, fmt.Sprintf("value has type %s, registry says double", t))
		}
		return
	case registry.TypeEnum, registry.TypeString:
		if v.Type() != attribute.STRING {
			c.add(sig, name, k, fmt.Sprintf("value has type %s, registry says %s", v.Type(), a.Type))
			return
		}
	case registry.TypeInt:
		if v.Type() != attribute.INT64 {
			c.add(sig, name, k, fmt.Sprintf("value has type %s, registry says %s", v.Type(), a.Type))
			return
		}
	case registry.TypeBool:
		if v.Type() != attribute.BOOL {
			c.add(sig, name, k, fmt.Sprintf("value has type %s, registry says %s", v.Type(), a.Type))
			return
		}
	}
	if v.Type() != attribute.STRING {
		return
	}
	s := v.AsString()
	if !a.AllowsValue(s) {
		c.add(sig, name, k, fmt.Sprintf("value %q is not a declared value", s))
	} else if !c.pol.FromDeclared(a, s) {
		c.add(sig, name, k, fmt.Sprintf("value %q is not declared in the registry", s))
	}
}

func (c *checker) metric(m metricdata.Metrics) {
	decl, ok := c.reg.Metrics[m.Name]
	if !ok || decl == nil {
		c.add(registry.SignalMetric, m.Name, "", "metric is not declared in the registry")
		return
	}
	var (
		inst   string
		bounds [][]float64
		sets   []attribute.Set
	)
	switch d := m.Data.(type) {
	case metricdata.Sum[int64]:
		inst, sets = sumInstrument(d.IsMonotonic), sumSets(d.DataPoints)
	case metricdata.Sum[float64]:
		inst, sets = sumInstrument(d.IsMonotonic), sumSets(d.DataPoints)
	case metricdata.Gauge[int64]:
		inst, sets = registry.InstrumentGauge, sumSets(d.DataPoints)
	case metricdata.Gauge[float64]:
		inst, sets = registry.InstrumentGauge, sumSets(d.DataPoints)
	case metricdata.Histogram[int64]:
		inst, bounds, sets = registry.InstrumentHistogram, histBounds(d.DataPoints), histSets(d.DataPoints)
		c.exponential(m.Name, decl, false)
	case metricdata.Histogram[float64]:
		inst, bounds, sets = registry.InstrumentHistogram, histBounds(d.DataPoints), histSets(d.DataPoints)
		c.exponential(m.Name, decl, false)
	case metricdata.ExponentialHistogram[int64]:
		inst, sets = registry.InstrumentHistogram, expSets(d.DataPoints)
		c.exponential(m.Name, decl, true)
	case metricdata.ExponentialHistogram[float64]:
		inst, sets = registry.InstrumentHistogram, expSets(d.DataPoints)
		c.exponential(m.Name, decl, true)
	default:
		c.add(registry.SignalMetric, m.Name, "", fmt.Sprintf("unsupported data type %T", m.Data))
		return
	}
	if inst != decl.Instrument {
		c.add(registry.SignalMetric, m.Name, "", fmt.Sprintf("instrument is %s, registry says %s", inst, decl.Instrument))
	}
	if m.Unit != decl.Unit {
		c.add(registry.SignalMetric, m.Name, "", fmt.Sprintf("unit is %q, registry says %q", m.Unit, decl.Unit))
	}
	if inst == registry.InstrumentHistogram && len(bounds) > 0 {
		if !decl.Exponential() && len(decl.Buckets) > 0 {
			for _, b := range bounds {
				if !slices.Equal(b, decl.Buckets) {
					c.add(registry.SignalMetric, m.Name, "", fmt.Sprintf("bucket bounds %v differ from registry %v", b, decl.Buckets))
					break
				}
			}
		}
	}
	for _, set := range sets {
		c.attrs(registry.SignalMetric, m.Name, set.ToSlice())
	}
}

// exponential flags a mismatch between the aggregation the data uses and the
// one the registry declares.
func (c *checker) exponential(name string, decl *registry.Metric, isExp bool) {
	if isExp != decl.Exponential() {
		got := registry.AggregationExplicit
		if isExp {
			got = registry.AggregationExponential
		}
		want := registry.AggregationExplicit
		if decl.Exponential() {
			want = registry.AggregationExponential
		}
		c.add(registry.SignalMetric, name, "", fmt.Sprintf("aggregation is %s, registry says %s", got, want))
	}
}

func sumInstrument(monotonic bool) string {
	if monotonic {
		return registry.InstrumentCounter
	}
	return registry.InstrumentUpDownCounter
}

func sumSets[N int64 | float64](dps []metricdata.DataPoint[N]) []attribute.Set {
	out := make([]attribute.Set, len(dps))
	for i, dp := range dps {
		out[i] = dp.Attributes
	}
	return out
}

func histSets[N int64 | float64](dps []metricdata.HistogramDataPoint[N]) []attribute.Set {
	out := make([]attribute.Set, len(dps))
	for i, dp := range dps {
		out[i] = dp.Attributes
	}
	return out
}

func histBounds[N int64 | float64](dps []metricdata.HistogramDataPoint[N]) [][]float64 {
	out := make([][]float64, len(dps))
	for i, dp := range dps {
		out[i] = dp.Bounds
	}
	return out
}

func expSets[N int64 | float64](dps []metricdata.ExponentialHistogramDataPoint[N]) []attribute.Set {
	out := make([]attribute.Set, len(dps))
	for i, dp := range dps {
		out[i] = dp.Attributes
	}
	return out
}

func fail(t testing.TB, what string, vs []Violation) {
	t.Helper()
	if len(vs) == 0 {
		return
	}
	lines := make([]string, len(vs))
	for i, v := range vs {
		lines[i] = "  " + v.String()
	}
	sort.Strings(lines)
	t.Errorf("%s break the registry (%d):\n%s", what, len(vs), strings.Join(lines, "\n"))
}

// AssertUploadable fails t when a span, span event, attribute key, enum value
// or resource key in spans is not declared in reg, or is forbidden. Output
// that passes is output the policy exporter keeps whole.
func AssertUploadable(t testing.TB, spans []sdktrace.ReadOnlySpan, reg *registry.Registry) {
	t.Helper()
	fail(t, "spans", CheckSpans(spans, reg))
}

// AssertMetricsConform fails t when a metric in rm is not declared in reg, or
// differs from its declaration in kind, unit, buckets or attributes.
func AssertMetricsConform(t testing.TB, rm metricdata.ResourceMetrics, reg *registry.Registry) {
	t.Helper()
	fail(t, "metrics", CheckMetrics(rm, reg))
}

// AssertLogsConform fails t when a log record breaks reg. See CheckLogs.
func AssertLogsConform(t testing.TB, recs []sdklog.Record, reg *registry.Registry) {
	t.Helper()
	fail(t, "logs", CheckLogs(recs, reg))
}
