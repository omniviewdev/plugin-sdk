package diagnostics

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"

	lifecyclepb "github.com/omniviewdev/plugin-sdk/proto/v1/lifecycle"
)

func TestRegistrationRules(t *testing.T) {
	r := NewRegistry()
	for _, name := range []string{"api.calls", "omniview.plugin.active", "omniview.plugin.self.", "omniview.plugin.self.Bad", "omniview.plugin.self.a b"} {
		if _, err := r.Counter(name, "1"); !errors.Is(err, ErrInvalidMetric) {
			t.Errorf("%q accepted: %v", name, err)
		}
	}
	if _, err := r.Histogram("omniview.plugin.self.h", "s", []float64{2, 1}); !errors.Is(err, ErrInvalidMetric) {
		t.Errorf("decreasing bounds accepted: %v", err)
	}
	if _, err := r.Histogram("omniview.plugin.self.h", "s", []float64{math.NaN()}); err == nil {
		t.Error("NaN bound accepted")
	}
	if _, err := r.Counter("omniview.plugin.self.c", "1"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Gauge("omniview.plugin.self.c", "1"); err == nil {
		t.Error("kind change accepted")
	}
	for i := 0; i < MaxGrantedMetrics; i++ {
		_, _ = r.Counter(fmt.Sprintf("omniview.plugin.self.m%d", i), "1")
	}
	if _, err := r.Counter("omniview.plugin.self.overflow", "1"); !errors.Is(err, ErrTooManyMetrics) {
		t.Errorf("metric cap: %v", err)
	}
}

func TestInvalidObservationsAreDroppedAndFlagged(t *testing.T) {
	r := NewRegistry()
	c, _ := r.Counter("omniview.plugin.self.calls", "1")
	g, _ := r.Gauge("omniview.plugin.self.g", "1")
	c.Add(1, Attr{KeyOperation, "get"}, Attr{KeyOutcome, "ok"})
	if _, truncated := r.Snapshot(); truncated {
		t.Fatal("valid data flagged")
	}
	c.Add(1, Attr{KeyOperation, "Pod/default/secret"}) // value rule
	c.Add(1, Attr{Key(99), "x"})                       // closed enum
	c.Add(1, Attr{KeyOperation, "a"}, Attr{KeyOperation, "b"})
	c.Add(1, Attr{KeyOperation, "a"}, Attr{KeyOutcome, "a"}, Attr{KeyPhase, "a"}, Attr{KeyState, "a"}, Attr{KeyReason, "a"})
	g.Set(math.Inf(1))
	metrics, truncated := r.Snapshot()
	metrics = withoutRuntime(metrics)
	if !truncated || len(metrics) != 1 || len(metrics[0].Points) != 1 || metrics[0].Points[0].Value != 1 {
		t.Fatalf("invalid data must be dropped: %v truncated=%v", metrics, truncated)
	}
}

func TestSeriesCapAndUnobservedAbsence(t *testing.T) {
	r := NewRegistry()
	c, _ := r.Counter("omniview.plugin.self.calls", "1")
	_, _ = r.Gauge("omniview.plugin.self.never", "1")
	for i := 0; i < MaxPoints+3; i++ {
		c.Add(1, Attr{KeyOperation, "op" + string(rune('a'+i))})
	}
	c.Add(2, Attr{KeyOperation, "opa"}) // existing series still updates at the cap
	metrics, truncated := r.Snapshot()
	metrics = withoutRuntime(metrics)
	if !truncated || len(metrics) != 1 || len(metrics[0].Points) != MaxPoints {
		t.Fatalf("metrics=%d truncated=%v", len(metrics), truncated)
	}
	if metrics[0].Points[0].Value != 3 {
		t.Fatalf("existing series not updated: %v", metrics[0].Points[0].Value)
	}
}

func TestHistogramBucketsAreUpperInclusive(t *testing.T) {
	r := NewRegistry()
	h, _ := r.Histogram("omniview.plugin.self.latency", "s", []float64{1, 2})
	for _, v := range []float64{0.5, 1, 1.5, 2, 9} {
		h.Observe(v)
	}
	p := mustOne(t, r).Points[0]
	if p.Count != 5 || p.Sum != 14 || p.BucketCounts[0] != 2 || p.BucketCounts[1] != 2 || p.BucketCounts[2] != 1 {
		t.Fatalf("%+v", p)
	}
}

func TestAttributeOrderDoesNotSplitSeries(t *testing.T) {
	r := NewRegistry()
	c, _ := r.Counter("omniview.plugin.self.calls", "1")
	c.Add(1, Attr{KeyOutcome, "ok"}, Attr{KeyOperation, "get"})
	c.Add(1, Attr{KeyOperation, "get"}, Attr{KeyOutcome, "ok"})
	if p := mustOne(t, r).Points; len(p) != 1 || p[0].Value != 2 {
		t.Fatalf("%v", p)
	}
}

func TestNilInstrumentsAreSafe(t *testing.T) {
	var c *Counter
	var g *Gauge
	var h *Histogram
	c.Add(1)
	g.Set(1)
	h.Observe(1)
}

func TestConcurrentSnapshotAndSpeed(t *testing.T) {
	r := NewRegistry()
	c, _ := r.Counter("omniview.plugin.self.calls", "1")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 2000; j++ {
				c.Add(1, Attr{KeyOperation, "get"})
				r.Snapshot()
			}
		}()
	}
	wg.Wait()
	if mustOne(t, r).Points[0].Value != 16000 {
		t.Fatal("lost increments")
	}
	// Snapshot must stay a single linear copy of the registry. The old guard was
	// a 200 µs wall-clock budget, which flaked under -race instrumentation. The
	// regressions it caught (extra per-point copies, nested or repeated work)
	// show up as extra allocations, which are deterministic and identical with
	// and without the race detector.
	full := NewRegistry()
	for i := range MaxMetrics {
		h, _ := full.Histogram(fmt.Sprintf("omniview.plugin.self.h%d", i), "s", []float64{1, 2, 3, 4})
		for j := 0; j < MaxPoints; j++ {
			h.Observe(1, Attr{KeyOperation, "op" + string(rune('a'+j))})
		}
	}
	// Per metric: DiagMetric, points slice, ids slice. Per point: DiagPoint,
	// bounds copy, bucket copy. Plus a few fixed allocations for the
	// instrument list, output slice and sorting. Each runtime slot is a metric,
	// its points slice and its point.
	const fixedSlack = 8
	budget := float64(MaxMetrics*(3+3*MaxPoints) + RuntimeSlots*3 + fixedSlack)
	if got := testing.AllocsPerRun(20, func() { full.Snapshot() }); got > budget {
		t.Fatalf("snapshot allocations = %v, want <= %v", got, budget)
	}
}

// withoutRuntime leaves a snapshot's plugin metrics: the runtime slots come with every one.
func withoutRuntime(metrics []*lifecyclepb.DiagMetric) []*lifecyclepb.DiagMetric {
	return slices.DeleteFunc(metrics, func(m *lifecyclepb.DiagMetric) bool {
		return strings.HasPrefix(m.GetName(), RuntimePrefix)
	})
}

func mustOne(t *testing.T, r *Registry) *struct {
	Points []*pt
} {
	t.Helper()
	m, _ := r.Snapshot()
	m = withoutRuntime(m)
	if len(m) != 1 {
		t.Fatalf("metrics=%d", len(m))
	}
	out := &struct{ Points []*pt }{}
	for _, p := range m[0].Points {
		out.Points = append(out.Points, &pt{p.Value, p.Count, p.Sum, p.BucketCounts})
	}
	return out
}

type pt struct {
	Value        float64
	Count        uint64
	Sum          float64
	BucketCounts []uint64
}
