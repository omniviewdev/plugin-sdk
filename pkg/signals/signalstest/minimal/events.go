package minimal

import (
	"context"
	"strconv"
	"sync"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// eventBatch is how many events a frame of a session holds at most.
const eventBatch = 8

// EventSource is the memory of the live events signal, in the order that the events were written. It is what
// signalstest writes to (a signalstest.EventSource). A session reads it from its start, and follows it.
type EventSource struct {
	mu     sync.Mutex
	events []event
	// changed is closed when an event is written. It is made when a reader first waits, so that a source that was waited
	// on in one bubble of testing/synctest is not in the next.
	changed chan struct{}
}

type event struct {
	at      int64
	message string
}

// Reset empties the source. It lets go of what a reader waits on without closing it: the sessions of before have ended,
// and theirs may be of another bubble of testing/synctest.
func (s *EventSource) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events, s.changed = nil, nil
}

// Add writes an event that happened at the instant, in microseconds.
func (s *EventSource) Add(message string, at int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event{at, message})
	s.wake()
}

func (s *EventSource) wake() {
	if s.changed != nil {
		close(s.changed)
		s.changed = nil
	}
}

// from returns the events from the offset on, and what is closed when there are more.
func (s *EventSource) from(offset int) ([]event, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.changed == nil {
		s.changed = make(chan struct{})
	}
	return s.events[min(offset, len(s.events)):], s.changed
}

// runEvents sends the events since the start that the request asks for, and only then says that the session is ready:
// a host that has heard ready has every one that the source held, those that came while the others were sent included.
// It then follows the source.
func (s *session) runEvents(ctx context.Context, r signals.OpenRequest, sink signals.Sink, source *EventSource) {
	defer close(s.done)
	// The subject of the session's events is in the table from the first frame on.
	var subject uint32
	ready := false
	for offset := 0; ; {
		held, changed := source.from(offset)
		for start := 0; start < len(held); start += eventBatch {
			batch := held[start:min(start+eventBatch, len(held))]
			if err := send(ctx, r, sink, batch, offset+start, &subject); err != nil {
				s.failed(ctx, sink)
				return
			}
		}
		offset += len(held)
		if !ready {
			if pending, _ := source.from(offset); len(pending) > 0 {
				continue
			}
			if err := sink.Report(ctx, signals.SessionEvent{Kind: signals.SessionReady}); err != nil {
				return
			}
			ready = true
		}
		if !r.Follow {
			_ = sink.Report(ctx, signals.SessionEvent{Kind: signals.SessionEnded, Cause: signals.EndCompleted})
			return
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return
		}
	}
}

// failed ends a session that the provider could not go on with, unless the host ended it.
func (s *session) failed(ctx context.Context, sink signals.Sink) {
	if ctx.Err() == nil {
		_ = sink.Report(ctx, signals.SessionEvent{Kind: signals.SessionEnded, Cause: signals.EndFailed})
	}
}

// send sends a frame of the events of a batch that are since the start of the request. first is the place of the batch
// in the source, which gives each event its id.
func send(
	ctx context.Context, r signals.OpenRequest, sink signals.Sink, batch []event, first int, subject *uint32,
) error {
	next := sink.Next()
	b := signals.NewEvents(signals.EventsSpec{
		Source: signals.Source{PluginID: PluginID, ConnectionID: r.Connection, Native: true},
		Stream: &next, Rows: len(batch),
	})
	introduced := *subject
	rows := 0
	for i, e := range batch {
		if e.at < r.Since {
			continue
		}
		if introduced == 0 {
			n, err := b.AddSubject(r.Origin.PluginID, r.Origin.Subject)
			if err != nil {
				return err
			}
			introduced = n
		}
		b.Event(signals.Event{
			Time: e.at, Severity: severity.Info, Reason: "Added", Message: e.message, Subject: introduced,
			ID: strconv.Itoa(first + i),
		})
		rows++
	}
	if rows == 0 {
		return nil
	}
	frame, err := b.Frame()
	if err == nil {
		err = sink.Send(ctx, frame)
	}
	if err != nil {
		return err
	}
	*subject = introduced
	return nil
}
