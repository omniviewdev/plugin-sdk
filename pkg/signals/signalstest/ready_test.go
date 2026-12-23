package signalstest_test

import (
	"context"
	"testing"
	"time"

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

// snapshotFirst sends the backlog that the source held when the session opened, says that it is ready, and only then
// sends what came while it sent the backlog.
type snapshotFirst struct {
	signals.Sink
	source *minimal.EventSource
	held   int
	sent   int
}

func (s *snapshotFirst) Send(ctx context.Context, f signals.Frame) error {
	s.sent += f.Rows
	if err := s.Sink.Send(ctx, f); err != nil {
		return err
	}
	if s.sent == s.held {
		return s.Sink.Report(ctx, signals.SessionEvent{Kind: signals.SessionReady})
	}
	return nil
}

func (s *snapshotFirst) Report(ctx context.Context, e signals.SessionEvent) error {
	if e.Kind == signals.SessionReady {
		return nil
	}
	return s.Sink.Report(ctx, e)
}

// An event that the source holds by the time that the session says that it is ready is one that the host has.
func TestAnEventThatComesDuringTheBacklogIsSentBeforeReady(t *testing.T) {
	p, fx := newMinimal()
	var held int
	source := &counted{EventSource: p.Happened}
	fx.Events.Source = source
	sink := func(s signals.Sink) signals.Sink {
		held = source.added
		return &snapshotFirst{Sink: s, source: p.Happened, held: held}
	}
	violations := signalstest.Check(t, misreports{base{p}, sink}, fx)
	require.Equal(t, []signalstest.Rule{signalstest.RuleReady}, rulesOf(violations), summary(violations))
}

// counted counts the events that the kit has written since it last emptied the source.
type counted struct {
	*minimal.EventSource
	added int
}

func (c *counted) Reset() {
	c.added = 0
	c.EventSource.Reset()
}

func (c *counted) Add(message string, at int64) {
	c.added++
	c.EventSource.Add(message, at)
}

// lateReady takes a moment to say that it is ready.
type lateReady struct{ signals.Sink }

func (s lateReady) Report(ctx context.Context, e signals.SessionEvent) error {
	if e.Kind == signals.SessionReady {
		time.Sleep(time.Millisecond)
	}
	return s.Sink.Report(ctx, e)
}

func TestASessionThatIsReadyAMomentLaterPasses(t *testing.T) {
	p, fx := newMinimal()
	violations := signalstest.Check(t, misreports{base{p}, func(s signals.Sink) signals.Sink { return lateReady{s} }}, fx)
	require.Empty(t, violations, summary(violations))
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
