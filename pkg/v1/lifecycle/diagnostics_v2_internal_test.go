package lifecycle

import (
	"context"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"

	"github.com/omniviewdev/plugin-sdk/pkg/diagnostics"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/live"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/privacy"
	lifecyclepb "github.com/omniviewdev/plugin-sdk/proto/v1/lifecycle"
)

func exemplarCtx() context.Context {
	return trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    trace.TraceID{0xab, 1},
		SpanID:     trace.SpanID{0xcd, 2},
		TraceFlags: trace.FlagsSampled,
	}))
}

func v2Server(reg *diagnostics.Registry, budget uint32) *Server {
	state := live.New(privacy.DefaultLevel)
	cfg := live.Config{Generation: 1, Level: privacy.DefaultLevel, DiagMetricBudget: budget, DiagSchemaVersion: 2}
	_, _, _ = state.Apply(cfg, nil)
	return &Server{
		PluginID: "p", Version: "9.9.9", Diagnostics: reg.SnapshotFor,
		StartUnixNano: reg.StartUnixNano(), Telemetry: state,
	}
}

// A host that merges points keeps the exemplar trace ID the plugin sent.
func TestSchema2CarriesExemplarBuildInfoAndRuntime(t *testing.T) {
	reg := diagnostics.NewRegistry()
	h, _ := reg.ExpHistogram("omniview.plugin.self.lat", "ms")
	h.RecordContext(exemplarCtx(), 42, diagnostics.Attr{Key: diagnostics.KeyKindClass, Value: "core"})
	client := dial(t, func(s *grpc.Server) { lifecyclepb.RegisterPluginLifecycleServer(s, v2Server(reg, 0)) })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := client.GetDiagnostics(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	info := resp.GetBuildInfo()
	if resp.GetSchemaVersion() != 2 || info.GetPluginVersion() != "9.9.9" || info.GetSdkVersion() == "" ||
		info.GetGoVersion() == "" {
		t.Fatalf("%+v", resp)
	}
	if len(resp.GetMetrics()) != 1+diagnostics.RuntimeSlots {
		t.Fatalf("metrics=%d", len(resp.GetMetrics()))
	}
	var lat *lifecyclepb.DiagMetric
	for _, m := range resp.GetMetrics() {
		if m.GetName() == "omniview.plugin.self.lat" {
			lat = m
		}
	}
	p := lat.GetPoints()[0]
	ex := p.GetExemplar()
	if p.GetExp() == nil || p.GetAttrs()[0].GetKey() != diagnostics.KeyKindClass || ex.GetTraceId()[0] != 0xab ||
		ex.GetValue() != 42 {
		t.Fatalf("%+v", p)
	}
}

func TestGrantedBudgetLimitsSchema2(t *testing.T) {
	reg := diagnostics.NewRegistry()
	for _, name := range []string{"a", "b", "c", "d"} {
		c, _ := reg.Counter("omniview.plugin.self."+name, "1")
		c.Add(1)
	}
	req := &lifecyclepb.GetDiagnosticsRequest{MaxSchemaVersion: 2}
	resp, err := v2Server(reg, 2).GetDiagnostics(context.Background(), req)
	if err != nil || len(resp.GetMetrics()) != 2+diagnostics.RuntimeSlots || !resp.GetTruncated() {
		t.Fatalf("%+v %v", resp, err)
	}
}
