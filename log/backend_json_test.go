package log_test

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace"

	logging "github.com/omniviewdev/plugin-sdk/log"
)

func spanContext(t *testing.T) (context.Context, trace.SpanContext) {
	t.Helper()
	tid, err := trace.TraceIDFromHex("0102030405060708090a0b0c0d0e0f10")
	if err != nil {
		t.Fatal(err)
	}
	sid, err := trace.SpanIDFromHex("0102030405060708")
	if err != nil {
		t.Fatal(err)
	}
	sc := trace.NewSpanContext(trace.SpanContextConfig{TraceID: tid, SpanID: sid, TraceFlags: trace.FlagsSampled})
	return trace.ContextWithSpanContext(context.Background(), sc), sc
}

func TestJSONBackendLineShape(t *testing.T) {
	var buf bytes.Buffer
	be := logging.NewDefaultHCLBackendTo("p", logging.LevelInfo, &buf, true).Named("runtime")
	lg := logging.New(logging.Config{Name: "plugin", Backend: be})
	ctx, sc := spanContext(t)

	lg.Warnw(ctx, "disk slow", "kind", "io")
	lg.Errorw(context.Background(), "boom")

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines = %d: %q", len(lines), buf.String())
	}
	var first, second map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("line not JSON: %v", err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatalf("line not JSON: %v", err)
	}
	if first["@level"] != "warn" || first["@message"] != "disk slow" || first["@module"] != "p.runtime" {
		t.Fatalf("metadata wrong: %v", first)
	}
	if first["kind"] != "io" {
		t.Fatalf("field missing: %v", first)
	}
	if first["trace_id"] != sc.TraceID().String() || first["span_id"] != sc.SpanID().String() {
		t.Fatalf("ids wrong: %v", first)
	}
	if second["@level"] != "error" {
		t.Fatalf("level = %v", second["@level"])
	}
	if _, ok := second["trace_id"]; ok {
		t.Fatalf("trace_id without span: %v", second)
	}
	if _, ok := second["span_id"]; ok {
		t.Fatalf("span_id without span: %v", second)
	}
}

func TestTextBackendWhenJSONOff(t *testing.T) {
	var buf bytes.Buffer
	be := logging.NewDefaultHCLBackendTo("p", logging.LevelInfo, &buf, false)
	rec := logging.Record{Timestamp: time.Now(), Level: logging.LevelWarn, Message: "hi"}
	if err := be.Write(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if strings.HasPrefix(strings.TrimSpace(out), "{") || !strings.Contains(out, "[WARN]") {
		t.Fatalf("not text: %q", out)
	}
}

func TestJSONFormatFromEnv(t *testing.T) {
	cases := map[string]bool{"": false, "json": true, "JSON": true, "\tjson": true, "text": false, "2": false}
	for val, want := range cases {
		t.Setenv(logging.LogFormatEnvironment, val)
		if got := logging.JSONFormatFromEnv(); got != want {
			t.Errorf("%q: got %v want %v", val, got, want)
		}
	}
}
