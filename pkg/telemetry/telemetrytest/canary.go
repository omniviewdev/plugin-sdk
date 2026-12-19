package telemetrytest

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// Leak is one place where a canary string showed up in exported data.
type Leak struct {
	Canary string
	// Where describes the field, for example `span "list" attribute k8s.pod.name`.
	Where string
}

func (l Leak) String() string { return fmt.Sprintf("canary %q in %s", l.Canary, l.Where) }

// Data is a set of exported telemetry to scan. Any field may be empty.
type Data struct {
	Spans   []sdktrace.ReadOnlySpan
	Metrics []metricdata.ResourceMetrics
	Logs    []sdklog.Record
}

// Scan finds every canary in d. A canary matches as a substring of any name,
// key, value, body or status text, so it also catches a canary that a
// formatter embeds in a longer string. Attribute keys are scanned too, which
// catches a canary used as a key.
func Scan(d Data, canaries ...string) []Leak {
	s := scanner{canaries: canaries}
	seen := map[*resource.Resource]bool{}
	res := func(r *resource.Resource) {
		if r == nil || seen[r] {
			return
		}
		seen[r] = true
		s.attrs("resource", r.Attributes())
	}
	for _, sp := range d.Spans {
		res(sp.Resource())
		w := fmt.Sprintf("span %q", sp.Name())
		s.text(w+" name", sp.Name())
		s.attrs(w, sp.Attributes())
		s.text(w+" status", sp.Status().Description)
		for _, ev := range sp.Events() {
			we := fmt.Sprintf("%s event %q", w, ev.Name)
			s.text(we+" name", ev.Name)
			s.attrs(we, ev.Attributes)
		}
		for _, l := range sp.Links() {
			s.attrs(w+" link", l.Attributes)
		}
		s.text(w+" scope", sp.InstrumentationScope().Name)
	}
	for _, rm := range d.Metrics {
		res(rm.Resource)
		for _, sm := range rm.ScopeMetrics {
			s.attrs("metric scope", sm.Scope.Attributes.ToSlice())
			for _, m := range sm.Metrics {
				w := fmt.Sprintf("metric %q", m.Name)
				s.text(w+" name", m.Name)
				s.text(w+" description", m.Description)
				s.text(w+" unit", m.Unit)
				s.metricData(w, m.Data)
			}
		}
	}
	for i := range d.Logs {
		r := &d.Logs[i]
		res(r.Resource())
		w := fmt.Sprintf("log %q", r.EventName())
		s.text(w+" event name", r.EventName())
		s.text(w+" body", r.Body().String())
		s.text(w+" severity text", r.SeverityText())
		var kvs []attribute.KeyValue
		r.WalkAttributes(func(kv attribute.KeyValue) bool {
			kvs = append(kvs, kv)
			return true
		})
		s.attrs(w, kvs)
	}
	return s.leaks
}

// AssertNoCanary fails t when any canary appears in d. A test sets canaries as
// raw names, paths, tokens and error text on its inputs, runs the code, and
// then passes everything the recorder holds.
func AssertNoCanary(t testing.TB, d Data, canaries ...string) {
	t.Helper()
	for _, c := range canaries {
		if c == "" {
			t.Fatal("telemetrytest: empty canary matches everything")
		}
	}
	leaks := Scan(d, canaries...)
	if len(leaks) == 0 {
		return
	}
	lines := make([]string, len(leaks))
	for i, l := range leaks {
		lines[i] = "  " + l.String()
	}
	sort.Strings(lines)
	t.Errorf("canary leaked into telemetry (%d):\n%s", len(leaks), strings.Join(lines, "\n"))
}

// AssertRecorderNoCanary scans everything r holds.
func AssertRecorderNoCanary(t testing.TB, r *Recorder, canaries ...string) {
	t.Helper()
	rm, err := r.Metrics(t.Context())
	if err != nil {
		t.Fatalf("telemetrytest: collect metrics: %v", err)
	}
	AssertNoCanary(t, Data{Spans: r.Spans(), Metrics: []metricdata.ResourceMetrics{rm}, Logs: r.Logs()}, canaries...)
}

type scanner struct {
	canaries []string
	leaks    []Leak
}

func (s *scanner) text(where, v string) {
	if v == "" {
		return
	}
	for _, c := range s.canaries {
		if strings.Contains(v, c) {
			s.leaks = append(s.leaks, Leak{Canary: c, Where: where})
		}
	}
}

func (s *scanner) attrs(where string, kvs []attribute.KeyValue) {
	for _, kv := range kvs {
		k := string(kv.Key)
		w := where + " attribute " + k
		s.text(where+" attribute key", k)
		s.text(w, kv.Value.String())
	}
}

func (s *scanner) metricData(w string, data metricdata.Aggregation) {
	switch d := data.(type) {
	case metricdata.Sum[int64]:
		scanPoints(s, w, d.DataPoints)
	case metricdata.Sum[float64]:
		scanPoints(s, w, d.DataPoints)
	case metricdata.Gauge[int64]:
		scanPoints(s, w, d.DataPoints)
	case metricdata.Gauge[float64]:
		scanPoints(s, w, d.DataPoints)
	case metricdata.Histogram[int64]:
		for _, dp := range d.DataPoints {
			s.attrs(w, dp.Attributes.ToSlice())
		}
	case metricdata.Histogram[float64]:
		for _, dp := range d.DataPoints {
			s.attrs(w, dp.Attributes.ToSlice())
		}
	case metricdata.ExponentialHistogram[int64]:
		for _, dp := range d.DataPoints {
			s.attrs(w, dp.Attributes.ToSlice())
		}
	case metricdata.ExponentialHistogram[float64]:
		for _, dp := range d.DataPoints {
			s.attrs(w, dp.Attributes.ToSlice())
		}
	}
}

func scanPoints[N int64 | float64](s *scanner, w string, dps []metricdata.DataPoint[N]) {
	for _, dp := range dps {
		s.attrs(w, dp.Attributes.ToSlice())
		for _, ex := range dp.Exemplars {
			s.attrs(w+" exemplar", ex.FilteredAttributes)
		}
	}
}
