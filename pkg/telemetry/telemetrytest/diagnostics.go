package telemetrytest

import (
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/diagnostics"
	lifecyclepb "github.com/omniviewdev/plugin-sdk/proto/v1/lifecycle"
)

// MetricBudget returns the number of plugin metrics a host with opts may
// receive: the granted budget, MaxMetrics when zero, capped at
// MaxGrantedMetrics. Reserved runtime metrics count apart.
func MetricBudget(opts diagnostics.Options) int {
	if opts.Budget == 0 {
		return diagnostics.MaxMetrics
	}

	return min(int(opts.Budget), diagnostics.MaxGrantedMetrics)
}

// AssertDiagnosticsBudget fails t when metrics, as served to a host that
// asked for opts, break the wire rules:
//   - more plugin metrics than MetricBudget, or more than RuntimeSlots
//     runtime metrics;
//   - a duplicate, invalid name, unit, attribute key or attribute value;
//   - more than MaxPoints points, MaxAttrs attributes or MaxBounds bounds;
//   - bucket counts that do not match bounds, or more than MaxExpBuckets
//     exponential buckets.
func AssertDiagnosticsBudget(t testing.TB, metrics []*lifecyclepb.DiagMetric, opts diagnostics.Options) {
	t.Helper()
	plugin, runtime := 0, 0
	names := map[string]bool{}
	for _, m := range metrics {
		if names[m.GetName()] {
			t.Errorf("diagnostics: metric %q appears twice", m.GetName())
		}
		names[m.GetName()] = true
		if strings.HasPrefix(m.GetName(), diagnostics.RuntimePrefix) {
			runtime++
		} else {
			plugin++
			if !diagnostics.ValidName(m.GetName()) {
				t.Errorf("diagnostics: metric name %q is not allowed", m.GetName())
			}
		}
		assertDiagMetric(t, m)
	}
	if budget := MetricBudget(opts); plugin > budget {
		t.Errorf("diagnostics: %d plugin metrics, budget is %d", plugin, budget)
	}
	if runtime > diagnostics.RuntimeSlots {
		t.Errorf("diagnostics: %d runtime metrics, limit is %d", runtime, diagnostics.RuntimeSlots)
	}
}

func assertDiagMetric(t testing.TB, m *lifecyclepb.DiagMetric) {
	t.Helper()
	name := m.GetName()
	if !diagnostics.ValidUnit(m.GetUnit()) {
		t.Errorf("diagnostics: metric %q has invalid unit %q", name, m.GetUnit())
	}
	if n := len(m.GetPoints()); n > diagnostics.MaxPoints {
		t.Errorf("diagnostics: metric %q has %d points, limit is %d", name, n, diagnostics.MaxPoints)
	}
	for _, p := range m.GetPoints() {
		if n := len(p.GetAttrs()); n > diagnostics.MaxAttrs {
			t.Errorf("diagnostics: metric %q has a point with %d attributes, limit is %d", name, n, diagnostics.MaxAttrs)
		}
		for _, a := range p.GetAttrs() {
			if !diagnostics.ValidKey(a.GetKey()) {
				t.Errorf("diagnostics: metric %q attribute key %v is not allowed", name, a.GetKey())
			}
			if !diagnostics.ValidValue(a.GetValue()) {
				t.Errorf("diagnostics: metric %q attribute value %q is not allowed", name, a.GetValue())
			}
		}
		assertDiagHistogram(t, name, p)
	}
}

func assertDiagHistogram(t testing.TB, name string, p *lifecyclepb.DiagPoint) {
	t.Helper()
	bn := len(p.GetBounds())
	if bn > diagnostics.MaxBounds {
		t.Errorf("diagnostics: metric %q has %d bounds, limit is %d", name, bn, diagnostics.MaxBounds)
	}
	if bn > 0 && len(p.GetBucketCounts()) != bn+1 {
		t.Errorf("diagnostics: metric %q has %d bucket counts for %d bounds", name, len(p.GetBucketCounts()), bn)
	}
	if n := len(p.GetExp().GetCounts()); n > diagnostics.MaxExpBuckets {
		t.Errorf("diagnostics: metric %q has %d exponential buckets, limit is %d", name, n, diagnostics.MaxExpBuckets)
	}
}
