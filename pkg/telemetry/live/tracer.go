package live

import (
	"context"
	"sync/atomic"

	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/embedded"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/privacy"
)

// SwitchTracerProvider sends spans to an inner provider while the consent
// level allows recording, and to an explicit noop provider at off. Tracers
// handed out earlier follow the switch, so a level change needs no restart.
type SwitchTracerProvider struct {
	embedded.TracerProvider

	inner trace.TracerProvider
	off   trace.TracerProvider
	on    atomic.Bool
}

// NewSwitchTracerProvider wraps inner and follows state's level. A nil state
// leaves the provider on. Call the returned cancel to stop following state.
func NewSwitchTracerProvider(inner trace.TracerProvider, state *State) (*SwitchTracerProvider, func()) {
	p := &SwitchTracerProvider{inner: inner, off: noop.NewTracerProvider()}
	if state == nil {
		p.on.Store(true)
		return p, func() {}
	}
	// Read the state, not the config passed in: a newer config may already
	// be in force when this call runs.
	cancel := state.OnChange(func(Config) { p.on.Store(recording(state.Level())) })
	p.on.Store(recording(state.Level()))
	return p, cancel
}

func recording(l privacy.Level) bool { return l != privacy.LevelOff }

// Recording reports whether spans currently reach the inner provider.
func (p *SwitchTracerProvider) Recording() bool { return p.on.Load() }

func (p *SwitchTracerProvider) current() trace.TracerProvider {
	if p.on.Load() {
		return p.inner
	}
	return p.off
}

// Tracer returns a tracer that asks the provider in force on every span.
func (p *SwitchTracerProvider) Tracer(name string, opts ...trace.TracerOption) trace.Tracer {
	return &switchTracer{p: p, name: name, opts: opts}
}

type switchTracer struct {
	embedded.Tracer

	p    *SwitchTracerProvider
	name string
	opts []trace.TracerOption
}

func (t *switchTracer) Start(
	ctx context.Context, name string, opts ...trace.SpanStartOption,
) (context.Context, trace.Span) {
	return t.p.current().Tracer(t.name, t.opts...).Start(ctx, name, opts...)
}
