package telemetrytest_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	otellog "go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"

	"github.com/omniviewdev/plugin-sdk/pkg/diagnostics"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/privacy"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/telemetrytest"
	lifecyclepb "github.com/omniviewdev/plugin-sdk/proto/v1/lifecycle"
)

// recordOK emits only declared telemetry.
func recordOK(ctx context.Context, rec *telemetrytest.Recorder) {
	tr := rec.TracerProvider().Tracer("t")
	ctx, root := tr.Start(ctx, "plugin.list")
	root.SetAttributes(attribute.String("omniview.outcome", "success"))
	_, child := tr.Start(ctx, "plugin.list.page")
	child.SetAttributes(attribute.Int("omniview.count_bucket", 3))
	child.End()
	root.End()

	m := rec.MeterProvider().Meter("t")
	c, _ := m.Int64Counter("omniview.plugin.requests", metric.WithUnit("{request}"))
	c.Add(ctx, 2, metric.WithAttributes(attribute.String("omniview.outcome", "success")))
	h, _ := m.Float64Histogram("omniview.plugin.latency", metric.WithUnit("ms"),
		metric.WithExplicitBucketBoundaries(1, 10, 100))
	h.Record(ctx, 5, metric.WithAttributes(attribute.String("omniview.outcome", "error")))

	var r otellog.Record
	r.SetEventName("plugin.warn")
	r.AddAttributes(attribute.String("omniview.outcome", "error"))
	rec.LoggerProvider().Logger("t").Emit(ctx, r)
}

func TestRecorderCollectsAllSignals(t *testing.T) {
	rec := telemetrytest.NewRecorder()
	t.Cleanup(func() { _ = rec.Close(context.Background()) })
	recordOK(t.Context(), rec)

	if got := len(rec.Spans()); got != 2 {
		t.Fatalf("spans = %d, want 2", got)
	}
	rm, err := rec.Metrics(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := len(rm.ScopeMetrics[0].Metrics); got != 2 {
		t.Fatalf("metrics = %d, want 2", got)
	}
	if logs := rec.Logs(); len(logs) != 1 || logs[0].EventName() != "plugin.warn" {
		t.Fatalf("logs = %v", logs)
	}
	rec.Reset()
	if len(rec.Spans()) != 0 || len(rec.Logs()) != 0 {
		t.Fatal("Reset kept spans or logs")
	}
}

func TestConformancePassesDeclaredTelemetry(t *testing.T) {
	reg := loadFragment(t)
	rec := telemetrytest.NewRecorder(telemetrytest.WithResource(
		resource.NewSchemaless(attribute.String("service.name", "p"))))
	recordOK(t.Context(), rec)
	rm, _ := rec.Metrics(t.Context())

	telemetrytest.AssertUploadable(t, rec.Spans(), reg)
	telemetrytest.AssertMetricsConform(t, rm, reg)
	telemetrytest.AssertLogsConform(t, rec.Logs(), reg)
}

func TestConformanceFindsViolations(t *testing.T) {
	reg := loadFragment(t)
	rec := telemetrytest.NewRecorder(telemetrytest.WithResource(
		resource.NewSchemaless(attribute.String("host.name", "h"))))
	ctx := t.Context()
	tr := rec.TracerProvider().Tracer("t")
	_, s := tr.Start(ctx, "plugin.list")
	s.SetAttributes(
		attribute.String("omniview.outcome", "weird"), // bad enum value
		attribute.String("k8s.pod.name", "x"),         // not declared on span
		attribute.String("undeclared.key", "x"),
	)
	s.AddEvent("not.declared")
	s.End()
	_, s = tr.Start(ctx, "plugin.undeclared")
	s.End()
	_, s = tr.Start(ctx, "plugin.list.page")
	s.SetAttributes(attribute.String("omniview.count_bucket", "three")) // wrong type
	s.End()

	m := rec.MeterProvider().Meter("t")
	c, _ := m.Int64UpDownCounter("omniview.plugin.requests", metric.WithUnit("s")) // kind and unit differ
	c.Add(ctx, 1)
	h, _ := m.Float64Histogram("omniview.plugin.latency", metric.WithUnit("ms"),
		metric.WithExplicitBucketBoundaries(1, 2))
	h.Record(ctx, 1)
	u, _ := m.Int64Counter("omniview.plugin.other")
	u.Add(ctx, 1)
	rm, _ := rec.Metrics(ctx)

	var r otellog.Record
	r.SetEventName("nope")
	rec.LoggerProvider().Logger("t").Emit(ctx, r)
	var plain otellog.Record
	plain.AddAttributes(attribute.String("host.name", "h"))
	rec.LoggerProvider().Logger("t").Emit(ctx, plain)

	var all []string
	for _, v := range telemetrytest.CheckSpans(rec.Spans(), reg) {
		all = append(all, v.String())
	}
	for _, v := range telemetrytest.CheckMetrics(rm, reg) {
		all = append(all, v.String())
	}
	for _, v := range telemetrytest.CheckLogs(rec.Logs(), reg) {
		all = append(all, v.String())
	}
	text := strings.Join(all, "\n")
	for _, want := range []string{
		`resource attribute host.name: key is forbidden`,
		`span plugin.list attribute omniview.outcome: value "weird" is not a declared value`,
		`span plugin.list attribute k8s.pod.name: key is not declared for this span`,
		`span plugin.list attribute undeclared.key: key is not declared for this span`,
		`event not.declared: span event is not declared in the registry`,
		`span plugin.undeclared: span is not declared in the registry`,
		`span plugin.list.page attribute omniview.count_bucket: value has type STRING, registry says int`,
		`metric omniview.plugin.requests: instrument is updown_counter, registry says counter`,
		`metric omniview.plugin.requests: unit is "s", registry says "{request}"`,
		`metric omniview.plugin.latency: bucket bounds [1 2] differ from registry [1 10 100]`,
		`metric omniview.plugin.other: metric is not declared in the registry`,
		`event nope: event is not declared in the registry`,
		`event attribute host.name: key is forbidden`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing violation %q in:\n%s", want, text)
		}
	}
}

func TestAssertFailsTest(t *testing.T) {
	reg := loadFragment(t)
	rec := telemetrytest.NewRecorder()
	_, s := rec.TracerProvider().Tracer("t").Start(t.Context(), "plugin.undeclared")
	s.End()
	ft := &fakeT{TB: t}
	telemetrytest.AssertUploadable(ft, rec.Spans(), reg)
	if !ft.failed {
		t.Fatal("AssertUploadable did not fail on an undeclared span")
	}
}

func TestCanaryFoundInEverySignal(t *testing.T) {
	const canary = "CANARY-7f3a"
	rec := telemetrytest.NewRecorder(telemetrytest.WithResource(
		resource.NewSchemaless(attribute.String("service.name", "p-"+canary+"-res"))))
	ctx := t.Context()
	_, s := rec.TracerProvider().Tracer("t").Start(ctx, "plugin.list")
	s.SetAttributes(attribute.String("omniview.outcome", "x"+canary))
	s.AddEvent("ev", traceEventAttr("k", canary))
	s.End()
	c, _ := rec.MeterProvider().Meter("t").Int64Counter("c")
	c.Add(ctx, 1, metric.WithAttributes(attribute.String("k", canary)))
	var r otellog.Record
	r.SetBody(attribute.StringValue("failed for " + canary))
	rec.LoggerProvider().Logger("t").Emit(ctx, r)
	rm, _ := rec.Metrics(ctx)

	leaks := telemetrytest.Scan(telemetrytest.Data{
		Spans: rec.Spans(), Metrics: []metricdata.ResourceMetrics{rm}, Logs: rec.Logs(),
	}, canary)
	var where []string
	for _, l := range leaks {
		where = append(where, l.Where)
	}
	text := strings.Join(where, "\n")
	for _, want := range []string{
		"resource attribute service.name",
		`span "plugin.list" attribute omniview.outcome`,
		`span "plugin.list" event "ev" attribute k`,
		`metric "c" attribute k`,
		`log "" body`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("canary not found at %q in:\n%s", want, text)
		}
	}

	ft := &fakeT{TB: t}
	telemetrytest.AssertRecorderNoCanary(ft, rec, canary)
	if !ft.failed {
		t.Fatal("AssertRecorderNoCanary did not fail on a leak")
	}
}

func TestCanaryCleanData(t *testing.T) {
	rec := telemetrytest.NewRecorder()
	recordOK(t.Context(), rec)
	telemetrytest.AssertRecorderNoCanary(t, rec, "CANARY-never-used")
}

func TestEmptyCanaryRejected(t *testing.T) {
	ft := &fakeT{TB: t}
	func() {
		defer func() { _ = recover() }() // fakeT.Fatal stops the goroutine via panic
		telemetrytest.AssertNoCanary(ft, telemetrytest.Data{}, "")
	}()
	if !ft.failed {
		t.Fatal("empty canary was accepted")
	}
}

func TestInventoryGolden(t *testing.T) {
	rec := telemetrytest.NewRecorder()
	recordOK(t.Context(), rec)
	// Repeat: duplicates merge.
	recordOK(t.Context(), rec)
	rm, _ := rec.Metrics(t.Context())
	inv := telemetrytest.Inventory{
		Spans:   telemetrytest.SpanInventory(rec.Spans()),
		Metrics: telemetrytest.MetricInventory(rm),
	}
	if len(inv.Spans) != 2 {
		t.Fatalf("inventory spans = %d, want 2 (duplicates must merge)", len(inv.Spans))
	}
	telemetrytest.AssertGolden(t, inv, filepath.Join("testdata", "inventory.golden.json"))
}

func TestGoldenDiffAndUpdate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "g.json")
	t.Setenv(telemetrytest.UpdateEnv, "")
	inv := telemetrytest.Inventory{Spans: []telemetrytest.SpanEntry{{Name: "a", Keys: []string{"k"}}}}

	ft := &fakeT{TB: t}
	func() {
		defer func() { _ = recover() }()
		telemetrytest.AssertGolden(ft, inv, path)
	}()
	if !ft.failed {
		t.Fatal("missing golden file did not fail")
	}

	t.Setenv(telemetrytest.UpdateEnv, "1")
	telemetrytest.AssertGolden(t, inv, path)
	t.Setenv(telemetrytest.UpdateEnv, "")
	telemetrytest.AssertGolden(t, inv, path)

	inv.Spans[0].Keys = []string{"other"}
	ft = &fakeT{TB: t}
	telemetrytest.AssertGolden(ft, inv, path)
	if !ft.failed || !strings.Contains(ft.msg, `+         "other"`) {
		t.Fatalf("changed inventory did not report a diff: failed=%v msg=%q", ft.failed, ft.msg)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}

func TestSpanInventoryParentage(t *testing.T) {
	rec := telemetrytest.NewRecorder()
	recordOK(t.Context(), rec)
	got := telemetrytest.SpanInventory(rec.Spans())
	if got[0].Name != "plugin.list" || got[0].Parent != "" {
		t.Errorf("root = %+v", got[0])
	}
	if got[1].Name != "plugin.list.page" || got[1].Parent != "plugin.list" {
		t.Errorf("child = %+v", got[1])
	}
}

func TestCaptureLogs(t *testing.T) {
	lg, logs := telemetrytest.CaptureLogs()
	lg.Debug("a")
	lg.Warn("b", "k", "v")
	lg.Error("c")
	logs.AssertLevels(t, "DEBUG", "WARN", "ERROR")
	logs.AssertNoCanary(t, "CANARY-x")

	ft := &fakeT{TB: t}
	logs.AssertNoCanary(ft, "\"k\"")
	if !ft.failed {
		t.Fatal("log canary not found")
	}

	bad := &telemetrytest.LogCapture{}
	_, _ = bad.Write([]byte("plain text\n"))
	if _, err := bad.Entries(); err == nil {
		t.Fatal("non-JSON line accepted")
	}
}

func diagMetric(name string, points int, attrs int) *lifecyclepb.DiagMetric {
	m := &lifecyclepb.DiagMetric{Name: name, Unit: "1"}
	for i := 0; i < points; i++ {
		p := &lifecyclepb.DiagPoint{}
		for j := 0; j < attrs; j++ {
			p.Attrs = append(p.Attrs, &lifecyclepb.DiagAttr{Key: lifecyclepb.DiagKey_DIAG_KEY_OPERATION, Value: "list"})
		}
		m.Points = append(m.Points, p)
	}
	return m
}

func diagMetrics(n int) []*lifecyclepb.DiagMetric {
	var out []*lifecyclepb.DiagMetric
	for i := 0; i < n; i++ {
		out = append(out, diagMetric(fmt.Sprintf("omniview.plugin.self.m%02d", i), 1, 0))
	}
	return out
}

func TestMetricBudget(t *testing.T) {
	for _, c := range []struct {
		opts diagnostics.Options
		want int
	}{
		{diagnostics.Options{}, diagnostics.LegacyMaxMetrics},
		{diagnostics.Options{Schema: 1, Budget: 48}, diagnostics.LegacyMaxMetrics},
		{diagnostics.Options{Schema: 2}, diagnostics.MaxMetrics},
		{diagnostics.Options{Schema: 2, Budget: 40}, 40},
		{diagnostics.Options{Schema: 2, Budget: 500}, diagnostics.MaxGrantedMetrics},
	} {
		if got := telemetrytest.MetricBudget(c.opts); got != c.want {
			t.Errorf("MetricBudget(%+v) = %d, want %d", c.opts, got, c.want)
		}
	}
}

func TestDiagnosticsBudgetCount(t *testing.T) {
	v1 := diagnostics.Options{}
	v2 := diagnostics.Options{Schema: diagnostics.SchemaVersion}
	v2big := diagnostics.Options{Schema: diagnostics.SchemaVersion, Budget: diagnostics.MaxGrantedMetrics}
	for _, c := range []struct {
		name string
		n    int
		opts diagnostics.Options
		fail bool
	}{
		{"v1 at limit", diagnostics.LegacyMaxMetrics, v1, false},
		{"v1 over", diagnostics.LegacyMaxMetrics + 1, v1, true},
		{"v2 default at limit", diagnostics.MaxMetrics, v2, false},
		{"v2 default over", diagnostics.MaxMetrics + 1, v2, true},
		{"v2 granted at limit", diagnostics.MaxGrantedMetrics, v2big, false},
		{"v2 granted over", diagnostics.MaxGrantedMetrics + 1, v2big, true},
	} {
		ft := &fakeT{TB: t}
		telemetrytest.AssertDiagnosticsBudget(ft, diagMetrics(c.n), c.opts)
		if ft.failed != c.fail {
			t.Errorf("%s: failed=%v, want %v (%s)", c.name, ft.failed, c.fail, ft.msg)
		}
	}
}

func TestDiagnosticsBudgetRules(t *testing.T) {
	v1 := diagnostics.Options{}
	v2 := diagnostics.Options{Schema: diagnostics.SchemaVersion}
	runtime := func(n int) []*lifecyclepb.DiagMetric {
		var out []*lifecyclepb.DiagMetric
		for i := 0; i < n; i++ {
			out = append(out, &lifecyclepb.DiagMetric{Name: fmt.Sprintf("%sx%d", diagnostics.RuntimePrefix, i), Unit: "1"})
		}
		return out
	}
	cases := []struct {
		name    string
		metrics []*lifecyclepb.DiagMetric
		opts    diagnostics.Options
		fail    bool
	}{
		{"ok", []*lifecyclepb.DiagMetric{diagMetric("omniview.plugin.self.ok", 16, 4)}, v1, false},
		{"points", []*lifecyclepb.DiagMetric{diagMetric("omniview.plugin.self.a", 17, 0)}, v1, true},
		{"attrs", []*lifecyclepb.DiagMetric{diagMetric("omniview.plugin.self.a", 1, 5)}, v1, true},
		{"name", []*lifecyclepb.DiagMetric{diagMetric("bad.name", 1, 0)}, v1, true},
		{"dup", []*lifecyclepb.DiagMetric{
			diagMetric("omniview.plugin.self.a", 1, 0), diagMetric("omniview.plugin.self.a", 1, 0),
		}, v1, true},
		{"buckets", []*lifecyclepb.DiagMetric{{
			Name:   "omniview.plugin.self.h",
			Points: []*lifecyclepb.DiagPoint{{Bounds: []float64{1, 2}, BucketCounts: []uint64{1}}},
		}}, v1, true},
		{"runtime slots v2", runtime(diagnostics.RuntimeSlots), v2, false},
		{"runtime over v2", runtime(diagnostics.RuntimeSlots + 1), v2, true},
		{"runtime in v1", runtime(1), v1, true},
		{"unit By", []*lifecyclepb.DiagMetric{{Name: "omniview.plugin.self.b", Unit: "By"}}, v1, false},
		{"exp in v1", []*lifecyclepb.DiagMetric{{Name: "omniview.plugin.self.e", Points: []*lifecyclepb.DiagPoint{
			{Exp: &lifecyclepb.DiagExpHistogram{Counts: []uint64{1}}}}}}, v1, true},
		{"exp in v2", []*lifecyclepb.DiagMetric{{Name: "omniview.plugin.self.e", Points: []*lifecyclepb.DiagPoint{
			{Exp: &lifecyclepb.DiagExpHistogram{Counts: []uint64{1}}}}}}, v2, false},
		{"exp too wide", []*lifecyclepb.DiagMetric{{Name: "omniview.plugin.self.e", Points: []*lifecyclepb.DiagPoint{
			{Exp: &lifecyclepb.DiagExpHistogram{Counts: make([]uint64, diagnostics.MaxExpBuckets+1)}}}}}, v2, true},
	}
	for _, c := range cases {
		ft := &fakeT{TB: t}
		telemetrytest.AssertDiagnosticsBudget(ft, c.metrics, c.opts)
		if ft.failed != c.fail {
			t.Errorf("%s: failed=%v, want %v (%s)", c.name, ft.failed, c.fail, ft.msg)
		}
	}
}

func TestFakeHostConfigAndPull(t *testing.T) {
	reg := diagnostics.NewRegistry()
	c, err := reg.Counter("omniview.plugin.self.calls", "{call}")
	if err != nil {
		t.Fatal(err)
	}
	c.Add(3)
	ctx := t.Context()
	host := telemetrytest.NewFakeHost(t, "p", reg)

	// No config yet: schema 1, no runtime metrics, no build info.
	resp := host.PullDiagnostics(t)
	if resp.GetSchemaVersion() != 1 || len(resp.GetMetrics()) != 1 || resp.GetBuildInfo() != nil {
		t.Fatalf("schema 1 pull = %v", resp)
	}

	ack, err := host.SetConfig(ctx, &lifecyclepb.TelemetryConfig{
		Level:             lifecyclepb.TelemetryLevel_TELEMETRY_LEVEL_LOCAL,
		DiagSchemaVersion: diagnostics.SchemaVersion,
		DiagMetricBudget:  40,
	})
	if err != nil || ack.GetAppliedGeneration() != 1 {
		t.Fatalf("SetConfig = %v, %v", ack, err)
	}
	if host.State.Level() != privacy.LevelLocal || host.State.Config().DiagMetricBudget != 40 {
		t.Fatalf("state did not follow config: %+v", host.State.Config())
	}
	resp = host.PullDiagnostics(t)
	if resp.GetSchemaVersion() != diagnostics.SchemaVersion || len(resp.GetMetrics()) != 1+diagnostics.RuntimeSlots {
		t.Fatalf("schema 2 pull has %d metrics at schema %d", len(resp.GetMetrics()), resp.GetSchemaVersion())
	}

	// Level flips with no restart; the diagnostics settings stay.
	if _, err = host.SetLevel(ctx, lifecyclepb.TelemetryLevel_TELEMETRY_LEVEL_OFF); err != nil {
		t.Fatal(err)
	}
	if host.State.Level() != privacy.LevelOff || host.State.Config().DiagMetricBudget != 40 {
		t.Fatalf("SetLevel changed more than the level: %+v", host.State.Config())
	}
}
