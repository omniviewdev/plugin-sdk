package lifecycle_test

import (
	"bytes"
	"context"
	"net"
	"testing"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/live"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/privacy"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/lifecycle"
	lifecyclepb "github.com/omniviewdev/plugin-sdk/proto/v1/lifecycle"
)

func telemetryClient(t *testing.T, state *live.State) *lifecycle.Client {
	t.Helper()
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	lifecyclepb.RegisterPluginLifecycleServer(server, &lifecycle.Server{PluginID: "p", Telemetry: state})
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	dialer := func(context.Context, string) (net.Conn, error) { return listener.Dial() }
	conn, err := grpc.NewClient("passthrough:///telemetry",
		grpc.WithContextDialer(dialer), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return lifecycle.NewClient(lifecyclepb.NewPluginLifecycleClient(conn))
}

const (
	levelAll   = lifecyclepb.TelemetryLevel_TELEMETRY_LEVEL_ALL
	levelOff   = lifecyclepb.TelemetryLevel_TELEMETRY_LEVEL_OFF
	levelError = lifecyclepb.TelemetryLevel_TELEMETRY_LEVEL_ERROR
	levelLocal = lifecyclepb.TelemetryLevel_TELEMETRY_LEVEL_LOCAL
)

func levelConfig(gen uint64, level lifecyclepb.TelemetryLevel) *lifecyclepb.TelemetryConfig {
	return &lifecyclepb.TelemetryConfig{Generation: gen, Level: level}
}

// The plan's acceptance test: the host flips the level all, off, all on a
// running plugin, and spans stop and resume with no restart.
func TestSetTelemetryConfigFlipsSpansWithoutRestart(t *testing.T) {
	state := live.New(privacy.LevelLocal)
	rec := tracetest.NewSpanRecorder()
	inner := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	provider, cancel := live.NewSwitchTracerProvider(inner, state)
	defer cancel()
	tracer := provider.Tracer("plugin") // taken once, before any change
	client := telemetryClient(t, state)
	ctx, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()

	steps := []struct {
		level lifecyclepb.TelemetryLevel
		want  int
	}{
		{levelAll, 1},
		{levelOff, 1},
		{levelAll, 2},
	}
	for i, step := range steps {
		ack, err := client.SetTelemetryConfig(ctx, levelConfig(uint64(i+1), step.level))
		if err != nil {
			t.Fatal(err)
		}
		caps := ack.GetCapabilities()
		if ack.GetAppliedGeneration() != uint64(i+1) || len(caps) != 1 || caps[0] != live.CapabilityV2 {
			t.Fatalf("ack = %+v", ack)
		}
		_, span := tracer.Start(context.Background(), "kubernetes.informer.sync")
		span.End()
		if got := len(rec.Ended()); got != step.want {
			t.Fatalf("step %d (%s): %d spans recorded, want %d", i, step.level, got, step.want)
		}
	}
}

func TestSetTelemetryConfigIgnoresOlderGenerations(t *testing.T) {
	state := live.New(privacy.LevelLocal)
	client := telemetryClient(t, state)
	ctx := context.Background()
	if _, err := client.SetTelemetryConfig(ctx, levelConfig(5, levelError)); err != nil {
		t.Fatal(err)
	}
	ack, err := client.SetTelemetryConfig(ctx, levelConfig(4, levelAll))
	if err != nil {
		t.Fatal(err)
	}
	if ack.GetAppliedGeneration() != 5 || state.Level() != privacy.LevelError {
		t.Fatalf("older generation applied: ack %d, level %s", ack.GetAppliedGeneration(), state.Level())
	}
}

func TestSetTelemetryConfigRejectsBadInput(t *testing.T) {
	state := live.New(privacy.LevelLocal)
	client := telemetryClient(t, state)
	ctx := context.Background()
	bad := []*lifecyclepb.TelemetryConfig{
		{Generation: 1}, // unspecified level
		{Generation: 1, Level: lifecyclepb.TelemetryLevel(99)},
		{Generation: 1, Level: levelAll, PseudonymKey: []byte("short")},
		{Generation: 1, Level: levelAll, LogLevel: lifecyclepb.TelemetryLogLevel(42)},
	}
	for i, cfg := range bad {
		_, err := client.SetTelemetryConfig(ctx, cfg)
		if status.Code(err) != codes.InvalidArgument {
			t.Errorf("case %d: err = %v, want InvalidArgument", i, err)
		}
	}
	if state.Generation() != 0 || state.Level() != privacy.LevelLocal {
		t.Fatalf("a refused config changed the state: gen %d level %s", state.Generation(), state.Level())
	}
}

func TestSetTelemetryConfigUnimplementedWithoutState(t *testing.T) {
	client := telemetryClient(t, nil)
	_, err := client.SetTelemetryConfig(context.Background(), levelConfig(1, levelAll))
	if status.Code(err) != codes.Unimplemented {
		t.Fatalf("err = %v, want Unimplemented", err)
	}
}

func TestSetTelemetryConfigCarriesKeyAndSettings(t *testing.T) {
	state := live.New(privacy.LevelLocal)
	client := telemetryClient(t, state)
	key := bytes.Repeat([]byte{7}, privacy.KeySize)
	deadline := time.Now().Add(time.Minute).Truncate(time.Millisecond)
	_, err := client.SetTelemetryConfig(context.Background(), &lifecyclepb.TelemetryConfig{
		Generation: 1,
		Level:      levelLocal,
		Sampling:   &lifecyclepb.TraceSampling{RootRatePerName: 0.5, SlowThresholdMs: 250, KeepErrors: true},
		LogLevel:   lifecyclepb.TelemetryLogLevel_TELEMETRY_LOG_LEVEL_WARN,
		Profiling: &lifecyclepb.TelemetryProfiling{
			Mode:           lifecyclepb.TelemetryProfilingMode_TELEMETRY_PROFILING_MODE_WINDOW,
			DeadlineUnixMs: deadline.UnixMilli(),
		},
		PseudonymKey: key,
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := state.Config()
	s := cfg.Sampling
	if s.SlowThreshold != 250*time.Millisecond || !s.KeepErrors || s.RootRatePerName != 0.5 {
		t.Errorf("sampling = %+v", s)
	}
	if cfg.LogLevel != live.LogLevelWarn || !cfg.Profiling.Deadline.Equal(deadline) {
		t.Errorf("config = %+v", cfg)
	}
	if !cfg.Profiling.Active(deadline.Add(-time.Second)) || cfg.Profiling.Active(deadline) {
		t.Error("a window grant must end at its deadline")
	}
	p, _ := privacy.NewPseudonymizer(key)
	if got := state.Ref("connection", "prod"); got == "" || got != p.RefKind("connection", "prod") {
		t.Errorf("ref = %q", got)
	}
}
