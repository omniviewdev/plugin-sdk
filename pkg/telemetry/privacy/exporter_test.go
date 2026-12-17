package privacy_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdkresource "go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/privacy"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/registry"
)

func starterPolicy(t *testing.T) *registry.Policy {
	t.Helper()
	r, err := registry.Parse(registry.StarterYAML)
	if err != nil {
		t.Fatal(err)
	}
	return r.Policy()
}

type dropCounter struct {
	mu sync.Mutex
	m  map[string]int
}

func (d *dropCounter) add(reason string, n int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.m == nil {
		d.m = map[string]int{}
	}
	d.m[reason] += n
}

// emit produces the same four spans for every scenario.
func emit(tp *sdktrace.TracerProvider) {
	tr := tp.Tracer("omniview.test")
	ctx := context.Background()
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	// 1. An error span full of things that must not leave the machine.
	_, s := tr.Start(ctx, "resource.list", trace.WithTimestamp(base))
	s.SetAttributes(
		attribute.String("omniview.op.domain", "resource"),
		attribute.String("omniview.outcome", "error"),
		attribute.String("error.type", "forbidden"),
		attribute.String("omniview.connection.ref", "0123456789abcdef"),
		attribute.String("omniview.connection.id", "arn:aws:eks:us-east-1:123456789012:cluster/prod"),
		attribute.String("k8s.namespace.name", "payments"),
		attribute.String("random.key", "x"),
		attribute.String("omniview.count_bucket", "lots"),        // invalid enum value
		attribute.Int("omniview.resource.kind_class", 3),         // wrong type
		attribute.String("omniview.resource.kind", "Deployment"), // local
	)
	s.RecordError(errors.New("open /Users/alice/.kube/config: permission denied for alice@example.com"),
		trace.WithStackTrace(true))
	s.AddEvent("cache.miss", trace.WithAttributes(attribute.String("omniview.resource.name", "api-7f9")))
	s.SetStatus(codes.Error, "list pods in arn:aws:eks:us-east-1:123456789012:cluster/prod: forbidden")
	s.End(trace.WithTimestamp(base.Add(20 * time.Millisecond)))

	// 2. Undeclared span name.
	_, s = tr.Start(ctx, "kubernetes.pods.list", trace.WithTimestamp(base))
	s.End(trace.WithTimestamp(base.Add(time.Millisecond)))

	// 3. Fast successful span.
	_, s = tr.Start(ctx, "plugin.load", trace.WithTimestamp(base))
	s.SetAttributes(attribute.String("omniview.plugin.id", "kubernetes"), attribute.String("omniview.outcome", "success"))
	s.End(trace.WithTimestamp(base.Add(5 * time.Millisecond)))

	// 4. Slow successful span with a technical string.
	_, s = tr.Start(ctx, "binding.call", trace.WithTimestamp(base))
	s.SetAttributes(
		attribute.String("omniview.binding.name", "ResourceService.List /home/bob/x"),
		attribute.String("omniview.outcome", "success"),
	)
	s.End(trace.WithTimestamp(base.Add(1500 * time.Millisecond)))
}

func newProvider(t *testing.T, exp sdktrace.SpanExporter) *sdktrace.TracerProvider {
	t.Helper()
	res := sdkresource.NewWithAttributes("",
		attribute.String("service.name", "omniview"),
		attribute.String("service.version", "1.2.3"),
		attribute.String("host.name", "alices-macbook"),
		attribute.StringSlice("process.command_args", []string{"/Applications/Omniview.app", "--token=x"}),
		attribute.String("omniview.install.id", "3f2a9c1e-7b4d-4e8a-9f00-123456789abc"),
		attribute.String("omniview.machine.cpu_class", "c9-16"),
		attribute.String("telemetry.sdk.language", "go"),
	)
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp), sdktrace.WithResource(res),
		sdktrace.WithSampler(sdktrace.AlwaysSample()))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	return tp
}

func names(spans tracetest.SpanStubs) string {
	var n []string
	for _, s := range spans {
		n = append(n, s.Name)
	}
	return strings.Join(n, ",")
}

func attrMap(kvs []attribute.KeyValue) map[string]attribute.Value {
	m := map[string]attribute.Value{}
	for _, kv := range kvs {
		m[string(kv.Key)] = kv.Value
	}
	return m
}

func TestPolicyExporterLevels(t *testing.T) {
	cases := []struct {
		level privacy.Level
		want  string
	}{
		{privacy.LevelOff, ""},
		{privacy.LevelLocal, ""},
		{privacy.LevelCrash, ""},
		{privacy.LevelError, "resource.list,binding.call"},
		{privacy.LevelAll, "resource.list,plugin.load,binding.call"},
	}
	for _, c := range cases {
		t.Run(string(c.level), func(t *testing.T) {
			mem := tracetest.NewInMemoryExporter()
			pe := privacy.NewPolicyExporter(mem, privacy.ExporterOptions{Policy: starterPolicy(t), Level: c.level})
			emit(newProvider(t, pe))
			if got := names(mem.GetSpans()); got != c.want {
				t.Errorf("level %s exported %q, want %q", c.level, got, c.want)
			}
		})
	}
}

func TestPolicyExporterUploadScrubbing(t *testing.T) {
	mem := tracetest.NewInMemoryExporter()
	drops := &dropCounter{}
	pe := privacy.NewPolicyExporter(mem, privacy.ExporterOptions{
		Policy: starterPolicy(t), Level: privacy.LevelAll, OnDrop: drops.add,
	})
	emit(newProvider(t, pe))
	spans := mem.GetSpans()
	if len(spans) != 3 {
		t.Fatalf("got %d spans", len(spans))
	}
	rl := spans[0]
	checkUploadedAttributes(t, attrMap(rl.Attributes))
	checkUploadedStatusAndException(t, rl)

	bc := attrMap(spans[2].Attributes)
	if got := bc["omniview.binding.name"].AsString(); got != "ResourceService.List /home/<user>/x" {
		t.Errorf("technical string not scrubbed: %q", got)
	}
	checkUploadedResource(t, attrMap(rl.Resource.Attributes()))

	st := pe.Stats()
	if st.SpansIn != 4 || st.SpansOut != 3 || st.SpansUndeclared != 1 {
		t.Errorf("stats = %+v", st)
	}
	if st.AttrsLocal < 3 || st.AttrsForbidden < 3 || st.AttrsInvalid != 2 || st.AttrsUndeclared < 1 ||
		st.ValuesScrubbed < 3 {
		t.Errorf("attr stats = %+v", st)
	}
	drops.mu.Lock()
	defer drops.mu.Unlock()
	if drops.m[privacy.DropUndeclaredSpan] != 1 || drops.m[privacy.DropLocalAttribute] < 3 ||
		drops.m[privacy.DropInvalidValue] != 2 {
		t.Errorf("OnDrop = %v", drops.m)
	}
}

func checkUploadedAttributes(t *testing.T, attrs map[string]attribute.Value) {
	t.Helper()
	for _, k := range []string{"omniview.op.domain", "omniview.outcome", "error.type"} {
		if _, ok := attrs[k]; !ok {
			t.Errorf("missing kept attribute %s", k)
		}
	}
	for _, k := range []string{
		"omniview.connection.ref", "omniview.connection.id", "k8s.namespace.name", "random.key",
		"omniview.count_bucket", "omniview.resource.kind_class", "omniview.resource.kind",
	} {
		if v, ok := attrs[k]; ok {
			t.Errorf("attribute %s leaked: %v", k, v.String())
		}
	}
}

func checkUploadedStatusAndException(t *testing.T, rl tracetest.SpanStub) {
	t.Helper()
	if rl.Status.Code != codes.Error || strings.Contains(rl.Status.Description, "123456789012") ||
		!strings.Contains(rl.Status.Description, "<eks-cluster>") {
		t.Errorf("status not scrubbed: %+v", rl.Status)
	}
	if len(rl.Events) != 1 || rl.Events[0].Name != "exception" {
		t.Fatalf("events = %+v", rl.Events)
	}
	ev := attrMap(rl.Events[0].Attributes)
	if msg := ev["exception.message"].AsString(); msg != "open /Users/<user>/.kube/config: permission denied for <email>" {
		t.Errorf("exception.message = %q", msg)
	}
	if _, ok := ev["exception.stacktrace"]; ok {
		t.Error("stacktrace (local class) uploaded")
	}
	if ev["exception.type"].AsString() != "*errors.errorString" {
		t.Errorf("exception.type = %q", ev["exception.type"].AsString())
	}
}

func checkUploadedResource(t *testing.T, res map[string]attribute.Value) {
	t.Helper()
	for _, k := range []string{"host.name", "process.command_args", "telemetry.sdk.language"} {
		if _, ok := res[k]; ok {
			t.Errorf("resource key %s leaked", k)
		}
	}
	if res["service.name"].AsString() != "omniview" ||
		res["omniview.install.id"].AsString() != "3f2a9c1e-7b4d-4e8a-9f00-123456789abc" ||
		res["omniview.machine.cpu_class"].AsString() != "c9-16" {
		t.Errorf("resource lost allowed keys: %v", res)
	}
}

func TestPolicyExporterLocalDestination(t *testing.T) {
	mem := tracetest.NewInMemoryExporter()
	pe := privacy.NewPolicyExporter(mem, privacy.ExporterOptions{
		Policy: starterPolicy(t), Level: privacy.LevelLocal, Destination: privacy.DestLocal,
	})
	emit(newProvider(t, pe))
	spans := mem.GetSpans()
	if got := names(spans); got != "resource.list,plugin.load,binding.call" {
		t.Fatalf("local store got %q", got)
	}
	attrs := attrMap(spans[0].Attributes)
	if attrs["omniview.connection.id"].AsString() != "arn:aws:eks:us-east-1:123456789012:cluster/prod" {
		t.Error("local store should keep raw local attributes")
	}
	if _, ok := attrs["omniview.connection.ref"]; !ok {
		t.Error("local store should keep refs")
	}
	if _, ok := attrs["k8s.namespace.name"]; ok {
		t.Error("forbidden key kept in local store")
	}
	ev := attrMap(spans[0].Events[0].Attributes)
	if !strings.Contains(ev["exception.message"].AsString(), "/Users/alice") {
		t.Error("local store should not scrub")
	}
	if _, ok := ev["exception.stacktrace"]; !ok {
		t.Error("local store should keep the stacktrace")
	}
	if _, ok := attrMap(spans[0].Resource.Attributes())["host.name"]; ok {
		t.Error("forbidden resource key kept locally")
	}
}

// A bundle is the person's explicit choice: no level gates it, refs stay, every
// other local value goes, and strings are scrubbed.
func TestPolicyExporterBundleDestination(t *testing.T) {
	mem := tracetest.NewInMemoryExporter()
	pe := privacy.NewPolicyExporter(mem, privacy.ExporterOptions{
		Policy: starterPolicy(t), Level: privacy.LevelOff, Destination: privacy.DestBundle,
	})
	emit(newProvider(t, pe))
	spans := mem.GetSpans()
	if got := names(spans); got != "resource.list,plugin.load,binding.call" {
		t.Fatalf("bundle got %q", got)
	}
	attrs := attrMap(spans[0].Attributes)
	if _, ok := attrs["omniview.connection.ref"]; !ok {
		t.Error("bundle should keep refs")
	}
	for _, k := range []string{"omniview.connection.id", "omniview.resource.kind", "k8s.namespace.name"} {
		if _, ok := attrs[k]; ok {
			t.Errorf("bundle kept %s", k)
		}
	}
	if strings.Contains(spans[0].Status.Description, "123456789012") {
		t.Errorf("bundle status not scrubbed: %q", spans[0].Status.Description)
	}
	if got := attrMap(spans[2].Attributes)["omniview.binding.name"].AsString(); strings.Contains(got, "/home/bob") {
		t.Errorf("bundle technical string not scrubbed: %q", got)
	}
}

func TestPolicyExporterSetLevel(t *testing.T) {
	mem := tracetest.NewInMemoryExporter()
	pe := privacy.NewPolicyExporter(mem, privacy.ExporterOptions{Policy: starterPolicy(t)})
	if pe.Level() != privacy.LevelLocal {
		t.Fatalf("default level %s", pe.Level())
	}
	tp := newProvider(t, pe)
	emit(tp)
	if n := len(mem.GetSpans()); n != 0 {
		t.Fatalf("exported %d spans at local", n)
	}
	pe.SetLevel(privacy.LevelAll)
	pe.SetLevel("bogus") // ignored
	emit(tp)
	if n := len(mem.GetSpans()); n != 3 {
		t.Fatalf("exported %d spans at all", n)
	}
	if err := pe.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestPolicyExporterConcurrent(t *testing.T) {
	mem := tracetest.NewInMemoryExporter()
	pe := privacy.NewPolicyExporter(mem, privacy.ExporterOptions{Policy: starterPolicy(t), Level: privacy.LevelAll})
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(pe, sdktrace.WithBatchTimeout(time.Millisecond)))
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				emit(tp)
				if j%10 == 0 {
					pe.SetLevel(privacy.LevelAll)
				}
			}
		}()
	}
	wg.Wait()
	if err := tp.ForceFlush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := len(mem.GetSpans()); got != 8*50*3 {
		t.Errorf("got %d spans", got)
	}
	_ = tp.Shutdown(context.Background())
}

func BenchmarkPolicyExporter(b *testing.B) {
	r, _ := registry.Parse(registry.StarterYAML)
	pe := privacy.NewPolicyExporter(discard{}, privacy.ExporterOptions{Policy: r.Policy(), Level: privacy.LevelAll})
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	for i := 0; i < 64; i++ {
		_, s := tp.Tracer("b").Start(context.Background(), "resource.list")
		s.SetAttributes(attribute.String("omniview.outcome", "success"), attribute.String("omniview.op.domain", "resource"),
			attribute.String("omniview.connection.id", "ctx"), attribute.String("undeclared", "x"))
		s.End()
	}
	spans := rec.Ended()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = pe.ExportSpans(context.Background(), spans)
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*len(spans)), "ns/span")
}

type discard struct{}

func (discard) ExportSpans(context.Context, []sdktrace.ReadOnlySpan) error { return nil }
func (discard) Shutdown(context.Context) error                             { return nil }

func TestPolicyExporterDropsScopeAttributes(t *testing.T) {
	mem := tracetest.NewInMemoryExporter()
	pe := privacy.NewPolicyExporter(mem, privacy.ExporterOptions{Policy: starterPolicy(t), Level: privacy.LevelAll})
	tp := newProvider(t, pe)
	tr := tp.Tracer("omniview.test", trace.WithInstrumentationVersion("1.0"),
		trace.WithInstrumentationAttributes(attribute.String("host.name", "alice-laptop")))
	_, s := tr.Start(context.Background(), "plugin.load")
	s.End()
	spans := mem.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("spans %d", len(spans))
	}
	sc := spans[0].InstrumentationScope
	if sc.Attributes.Len() != 0 || sc.Name != "omniview.test" || sc.Version != "1.0" {
		t.Errorf("scope %+v", sc)
	}
	ro := spans.Snapshots()[0]
	//nolint:staticcheck // the deprecated accessor must be filtered too.
	if lib := ro.InstrumentationLibrary(); lib.Attributes.Len() != 0 {
		t.Errorf("library %+v", lib)
	}
}

func TestPolicyExporterExceptionEscapedFollowsRegistry(t *testing.T) {
	export := func(t *testing.T, yaml string) map[string]attribute.Value {
		t.Helper()
		r, err := registry.Parse([]byte(yaml))
		if err != nil {
			t.Fatal(err)
		}
		mem := tracetest.NewInMemoryExporter()
		pe := privacy.NewPolicyExporter(mem, privacy.ExporterOptions{Policy: r.Policy(), Level: privacy.LevelAll})
		tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(pe))
		t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
		_, s := tp.Tracer("t").Start(context.Background(), "a.b")
		s.AddEvent("exception", trace.WithAttributes(
			attribute.String("exception.type", "x"), attribute.Bool("exception.escaped", true)))
		s.End()
		spans := mem.GetSpans()
		if len(spans) != 1 || len(spans[0].Events) != 1 {
			t.Fatalf("spans %+v", spans)
		}
		return attrMap(spans[0].Events[0].Attributes)
	}
	const base = `
version: 1
attributes:
  exception.type: {type: string, class: technical, owner: core}
spans:
  a.b: {owner: core, expires: never, attributes: []}
`
	if _, ok := export(t, base)["exception.escaped"]; ok {
		t.Error("undeclared exception.escaped exported")
	}
	if v, ok := export(t, base)["exception.type"]; !ok || v.AsString() != "x" {
		t.Error("declared exception.type dropped")
	}
	declared := strings.Replace(base, "attributes:\n",
		"attributes:\n  exception.escaped: {type: bool, class: technical, owner: core}\n", 1)
	if v, ok := export(t, declared)["exception.escaped"]; !ok || !v.AsBool() {
		t.Error("declared exception.escaped dropped")
	}
	forbidden := base + "forbidden: [exception.escaped]\n"
	if _, ok := export(t, forbidden)["exception.escaped"]; ok {
		t.Error("forbidden exception.escaped exported")
	}
}
