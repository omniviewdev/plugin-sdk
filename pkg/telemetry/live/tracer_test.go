package live_test

import (
	"context"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/live"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/privacy"
)

func TestSwitchTracerProviderFollowsLevel(t *testing.T) {
	s := live.New(privacy.LevelOff)
	rec := tracetest.NewSpanRecorder()
	p, cancel := live.NewSwitchTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)), s)
	tracer := p.Tracer("t")
	span := func() {
		_, sp := tracer.Start(context.Background(), "op")
		sp.End()
	}
	span()
	if p.Recording() || len(rec.Ended()) != 0 {
		t.Fatal("recorded at off")
	}
	_, _, _ = s.Apply(live.Config{Generation: 1, Level: privacy.LevelLocal}, nil)
	span()
	if !p.Recording() || len(rec.Ended()) != 1 {
		t.Fatalf("not recorded at local: %d", len(rec.Ended()))
	}
	cancel()
	_, _, _ = s.Apply(live.Config{Generation: 2, Level: privacy.LevelOff}, nil)
	if !p.Recording() {
		t.Fatal("provider still follows the state after cancel")
	}
}

func TestSwitchTracerProviderWithoutState(t *testing.T) {
	p, cancel := live.NewSwitchTracerProvider(sdktrace.NewTracerProvider(), nil)
	defer cancel()
	if !p.Recording() {
		t.Fatal("a provider with no state must record")
	}
}
