package telemetrytest

import (
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/diagnostics"
	lifecyclepb "github.com/omniviewdev/plugin-sdk/proto/v1/lifecycle"
)

// MetricBudget returns the number of plugin metrics a host with opts may
// receive: LegacyMaxMetrics for schema 1, else the granted budget (MaxMetrics
// when zero, capped at MaxGrantedMetrics). Reserved runtime metrics count
// apart, see DiagnosticsLimit.
func MetricBudget(opts diagnostics.Options) int {
	switch {
	case opts.Schema < diagnostics.SchemaVersion:
		return diagnostics.LegacyMaxMetrics
	case opts.Budget == 0:
		return diagnostics.MaxMetrics
	default:
		return min(int(opts.Budget), diagnostics.MaxGrantedMetrics)
	}
}

// AssertDiagnosticsBudget fails t when metrics, as served to a host that
// asked for opts, break the wire rules:
//   - more plugin metrics than MetricBudget, or more than RuntimeSlots
//     runtime metrics (and none for schema 1);
//   - a duplicate, invalid name, unit, attribute key or attribute value;
//   - more than MaxPoints points, MaxAttrs attributes or MaxBounds bounds;
//   - bucket counts that do not match bounds, or more than MaxExpBuckets
//     exponential buckets;
//   - exemplars, exponential buckets or schema 2 keys in a schema 1 payload.
func AssertDiagnosticsBudget(t testing.TB, metrics []*lifecyclepb.DiagMetric, opts diagnostics.Options) {
	t.Helper()
	v2 := opts.Schema >= diagnostics.SchemaVersion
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
		assertDiagMetric(t, m, v2)
	}
	if budget := MetricBudget(opts); plugin > budget {
		t.Errorf("diagnostics: %d plugin metrics, budget is %d", plugin, budget)
	}
	if limit := runtimeLimit(v2); runtime > limit {
		t.Errorf("diagnostics: %d runtime metrics, limit is %d", runtime, limit)
	}
}

func runtimeLimit(v2 bool) int {
	if v2 {
		return diagnostics.RuntimeSlots
	}
	return 0
}

func assertDiagMetric(t testing.TB, m *lifecyclepb.DiagMetric, v2 bool) {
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
			if !v2 && a.GetKey() > diagnostics.KeyEvent {
				t.Errorf("diagnostics: metric %q has schema 2 key %v in a schema 1 payload", name, a.GetKey())
			}
			if !diagnostics.ValidValue(a.GetValue()) {
				t.Errorf("diagnostics: metric %q attribute value %q is not allowed", name, a.GetValue())
			}
		}
		assertDiagHistogram(t, name, p, v2)
	}
}

func assertDiagHistogram(t testing.TB, name string, p *lifecyclepb.DiagPoint, v2 bool) {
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
	if !v2 && (p.GetExemplar() != nil || p.GetExp() != nil) {
		t.Errorf("diagnostics: metric %q has a schema 2 field in a schema 1 payload", name)
	}
}
