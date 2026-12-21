package signalsplugin

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/trace"

	"github.com/omniviewdev/plugin-sdk/internal/traceprop"
)

// lifetime forwards the deadline, the end and the reason for it of a context, and no value. A value of the caller's
// context (its outgoing metadata, the plugin context that the SDK's middleware turns into a requester, a connection and
// its data, baggage, a custom cancellation cause) is another party's authority or text, and a signals call carries none
// of it.
type lifetime struct{ parent context.Context }

func (c lifetime) Deadline() (time.Time, bool) { return c.parent.Deadline() }
func (c lifetime) Done() <-chan struct{}       { return c.parent.Done() }
func (c lifetime) Err() error                  { return c.parent.Err() }
func (lifetime) Value(any) any                 { return nil }

// callContext returns the context that a call is made with: the caller's cancellation and deadline, and its trace ids,
// which go out as the traceparent alone. The trace state is dropped, because it is text that the caller chose, and the
// span is a link and not a live span that a plugin could annotate.
func callContext(ctx context.Context) context.Context {
	clean := context.Context(lifetime{ctx})
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		clean = trace.ContextWithSpanContext(clean, sc.WithTraceState(trace.TraceState{}))
	}
	return traceprop.InjectOnly(clean)
}
