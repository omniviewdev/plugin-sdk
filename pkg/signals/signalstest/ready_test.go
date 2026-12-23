package signalstest_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/signalstest"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/signalstest/minimal"
)

// misreports is the minimal provider whose sessions of events report through a sink of the test's.
type misreports struct {
	base
	sink func(signals.Sink) signals.Sink
}

func (p misreports) Open(ctx context.Context, r signals.OpenRequest, sink signals.Sink) (signals.Session, error) {
	if r.Signals[0] == minimal.Events {
		sink = p.sink(sink)
	}
	return p.base.Open(ctx, r, sink)
}

// readyFirst says that the session is ready before it sends anything, and swallows the ready that comes later.
type readyFirst struct {
	signals.Sink
	said bool
}

func (s *readyFirst) Send(ctx context.Context, f signals.Frame) error {
	if !s.said {
		s.said = true
		if err := s.Sink.Report(ctx, signals.SessionEvent{Kind: signals.SessionReady}); err != nil {
			return err
		}
	}
	return s.Sink.Send(ctx, f)
}

func (s *readyFirst) Report(ctx context.Context, e signals.SessionEvent) error {
	if e.Kind == signals.SessionReady {
		return nil
	}
	return s.Sink.Report(ctx, e)
}

// neverReady says nothing of its backlog.
type neverReady struct{ signals.Sink }

func (s neverReady) Report(ctx context.Context, e signals.SessionEvent) error {
	if e.Kind == signals.SessionReady {
		return nil
	}
	return s.Sink.Report(ctx, e)
}

func TestASessionOfEventsIsReadyOnlyAfterItsBacklog(t *testing.T) {
	for name, sink := range map[string]func(signals.Sink) signals.Sink{
		"ready before the backlog": func(s signals.Sink) signals.Sink { return &readyFirst{Sink: s} },
		"never ready":              func(s signals.Sink) signals.Sink { return neverReady{s} },
	} {
		p, fx := newMinimal()
		violations := signalstest.Check(t, misreports{base{p}, sink}, fx)
		require.Equal(t, []signalstest.Rule{signalstest.RuleReady}, rulesOf(violations), "%s: %s", name, summary(violations))
	}
}

func TestEventsThatStreamHaveFixtures(t *testing.T) {
	p, fx := newMinimal()
	fx.Events = nil
	violations := signalstest.Check(t, p, fx)
	require.Equal(t, []signalstest.Rule{signalstest.RuleFixtures}, rulesOf(violations), summary(violations))

	p, fx = newMinimal()
	fx.Events.Request.Since = 0
	violations = signalstest.Check(t, p, fx)
	require.Equal(t, []signalstest.Rule{signalstest.RuleFixtures}, rulesOf(violations), "no start: "+summary(violations))
}
