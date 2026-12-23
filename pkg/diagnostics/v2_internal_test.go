package diagnostics

import (
	"context"
	"fmt"
	"math"
	"testing"

	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"

	lifecyclepb "github.com/omniviewdev/plugin-sdk/proto/v1/lifecycle"
)

func sampledCtx(id byte, sampled bool) context.Context {
	flags := trace.TraceFlags(0)
	if sampled {
		flags = trace.FlagsSampled
	}
	return trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    trace.TraceID{id, 1},
		SpanID:     trace.SpanID{id, 2},
		TraceFlags: flags,
	}))
}

func TestValidUnitAcceptsUCUM(t *testing.T) {
	for _, u := range []string{"ms", "By", "KiBy", "By/s", "Cel", "%", "1", "{call}", ""} {
		if !ValidUnit(u) {
			t.Errorf("%q rejected", u)
		}
	}
	for _, u := range []string{"a b", "ms;", "this_unit_is_far_too_long_to_use"} {
		if ValidUnit(u) {
			t.Errorf("%q accepted", u)
		}
	}
}

func TestClassKeysAreAccepted(t *testing.T) {
	r := NewRegistry()
	c, _ := r.Counter("omniview.plugin.self.calls", "{call}")
	c.Add(1, Attr{KeyKindClass, "core"}, Attr{KeyReasonClass, "timeout"})
	c.Add(2, Attr{KeyOutcome, "ok"})
	m, trunc := r.Snapshot()
	if trunc || len(m[0].GetPoints()) != 2 {
		t.Fatalf("a point was lost: %v trunc=%v", m[0].GetPoints(), trunc)
	}
}

func TestExemplarKeepsSlowestSampledAndResets(t *testing.T) {
	r := NewRegistry()
	h, _ := r.Histogram("omniview.plugin.self.lat", "ms", []float64{10, 100})
	h.RecordContext(sampledCtx(1, true), 50)
	h.RecordContext(sampledCtx(2, true), 80)
	h.RecordContext(sampledCtx(3, true), 20)
	h.RecordContext(sampledCtx(4, false), 900) // slowest, but not sampled
	h.Observe(950)                             // no span
	m, _ := r.Snapshot()
	p := m[0].GetPoints()[0]
	ex := p.GetExemplar()
	if p.GetCount() != 5 || ex == nil || ex.GetTraceId()[0] != 2 || ex.GetValue() != 80 || ex.GetTimeUnixNs() == 0 {
		t.Fatalf("%+v", p)
	}
	m, _ = r.Snapshot()
	if m[0].GetPoints()[0].GetExemplar() != nil {
		t.Fatal("exemplar survived the pull")
	}
}

func TestExpHistogramBucketsAndScaleDown(t *testing.T) {
	r := NewRegistry()
	h, _ := r.ExpHistogram("omniview.plugin.self.lat", "ms")
	for _, v := range []float64{0, 1, 2, 3, 4} {
		h.Observe(v)
	}
	h.Observe(-1)
	m, trunc := r.Snapshot()
	e := m[0].GetPoints()[0].GetExp()
	point := m[0].GetPoints()[0]
	if !trunc || e == nil || e.GetZeroCount() != 1 || point.GetCount() != 5 || len(point.GetBounds()) != 0 {
		t.Fatalf("%+v trunc=%v", m[0].GetPoints()[0], trunc)
	}
	var total uint64
	for _, c := range e.GetCounts() {
		total += c
	}
	if total != 4 {
		t.Fatalf("bucket total %d", total)
	}
	// 1 sits at the upper edge of bucket (base^(i), base^(i+1)] with i+1 = 0.
	if i := expIndex(1, 3); i != -1 {
		t.Fatalf("index(1)=%d", i)
	}
	if i := expIndex(2, 3); i != 7 {
		t.Fatalf("index(2)=%d", i)
	}
	// A huge range must lower the scale to stay in MaxExpBuckets, losing no count.
	w, _ := r.ExpHistogram("omniview.plugin.self.wide", "By")
	for e := -40; e <= 40; e += 4 {
		w.Observe(math.Exp2(float64(e)))
	}
	m, _ = r.Snapshot()
	var wide *lifecyclepb.DiagExpHistogram
	for _, mm := range m {
		if mm.GetName() == "omniview.plugin.self.wide" {
			wide = mm.GetPoints()[0].GetExp()
		}
	}
	var sum uint64
	for _, c := range wide.GetCounts() {
		sum += c
	}
	if len(wide.GetCounts()) > MaxExpBuckets || wide.GetScale() >= expStartScale || sum != 21 {
		t.Fatalf("scale=%d buckets=%d sum=%d", wide.GetScale(), len(wide.GetCounts()), sum)
	}
}

func TestBudgetAndRuntimeSlots(t *testing.T) {
	r := NewRegistry()
	for i := 0; i < MaxGrantedMetrics; i++ {
		c, err := r.Counter(fmt.Sprintf("omniview.plugin.self.m%02d", i), "1")
		if err != nil {
			t.Fatal(err)
		}
		c.Add(1)
	}
	count := func(o Options) (int, bool) {
		m, trunc := r.SnapshotFor(o)
		return len(m), trunc
	}
	if n, trunc := count(Options{}); n != MaxMetrics+RuntimeSlots || !trunc {
		t.Errorf("default budget: %d %v", n, trunc)
	}
	if n, trunc := count(Options{Budget: 40}); n != 40+RuntimeSlots || !trunc {
		t.Errorf("granted 40: %d %v", n, trunc)
	}
	if n, trunc := count(Options{Budget: 1000}); n != MaxGrantedMetrics+RuntimeSlots || trunc {
		t.Errorf("capped: %d %v", n, trunc)
	}
	m, _ := r.SnapshotFor(Options{Budget: 3})
	if m[0].GetName() != "omniview.plugin.self.m00" {
		t.Errorf("earliest registered must win: %s", m[0].GetName())
	}
	seen := map[string]string{}
	for _, mm := range m {
		seen[mm.GetName()] = mm.GetUnit()
	}
	if seen[RuntimeHeap] != "By" || seen[RuntimeGoroutines] == "" || seen[RuntimeGCPause] != "ms" {
		t.Errorf("runtime slots: %v", seen)
	}
	if _, err := r.Gauge(RuntimeHeap, "By"); err == nil {
		t.Error("reserved name accepted")
	}
}

func TestV2PayloadRoundTrips(t *testing.T) {
	r := NewRegistry()
	h, _ := r.ExpHistogram("omniview.plugin.self.lat", "ms")
	h.RecordContext(sampledCtx(7, true), 12, Attr{KeyKindClass, "core"})
	m, _ := r.Snapshot()
	wire, err := proto.Marshal(&lifecyclepb.GetDiagnosticsResponse{
		SchemaVersion: 2, Metrics: m, BuildInfo: BuildInfo("1.2.3"),
	})
	if err != nil {
		t.Fatal(err)
	}
	back := &lifecyclepb.GetDiagnosticsResponse{}
	if err = proto.Unmarshal(wire, back); err != nil {
		t.Fatal(err)
	}
	p := back.GetMetrics()[0].GetPoints()[0]
	info := back.GetBuildInfo()
	if p.GetExemplar().GetTraceId()[0] != 7 || p.GetExp() == nil || info.GetPluginVersion() != "1.2.3" ||
		info.GetGoVersion() == "" {
		t.Fatalf("%+v", back)
	}
}
