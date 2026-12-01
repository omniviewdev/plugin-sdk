package logtest

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/types"
	logsv2 "github.com/omniviewdev/plugin-sdk/pkg/v2/logs"
)

// Resolver is a programmable logsv2.SourceResolver. A call lists the sources the resolver holds;
// when the call watches, Add, Update, Remove and Send report changes of the catalog to the
// session, and CloseEvents closes its event channel. The event channel also closes when the
// session ends, as the contract of logsv2.ResolveResult asks.
//
// A Resolver is safe for concurrent use.
type Resolver struct {
	t testing.TB

	mu       sync.Mutex
	sources  []logsv2.LogSource
	err      error
	requests []logsv2.ResolveRequest
	watchers []*watcher
}

// watcher is the stream of events of one watching call: events wait in a queue until the
// session takes them.
type watcher struct {
	queue   []logsv2.SourceEvent
	closing bool          // close the channel once the queue is empty
	done    bool          // the channel is closed
	wake    chan struct{} // capacity 1
}

// NewResolver returns a resolver that lists sources. t receives the failures of its helpers.
func NewResolver(t testing.TB, sources ...logsv2.LogSource) *Resolver {
	return &Resolver{t: t, sources: slices.Clone(sources)}
}

// SetSources replaces the sources that later calls list; a session that exists is not affected.
func (r *Resolver) SetSources(sources ...logsv2.LogSource) {
	r.mu.Lock()
	r.sources = slices.Clone(sources)
	r.mu.Unlock()
}

// Fail makes the calls that come after it return err; nil makes them succeed again.
func (r *Resolver) Fail(err error) {
	r.mu.Lock()
	r.err = err
	r.mu.Unlock()
}

// Requests returns the requests the resolver was called with, in order.
func (r *Resolver) Requests() []logsv2.ResolveRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.requests)
}

// Resolve is the logsv2.SourceResolver of the resolver.
func (r *Resolver) Resolve(pctx *types.PluginContext, req logsv2.ResolveRequest) (*logsv2.ResolveResult, error) {
	r.mu.Lock()
	r.requests = append(r.requests, req)
	sources, err := slices.Clone(r.sources), r.err
	var w *watcher
	if err == nil && req.Watch {
		w = &watcher{wake: make(chan struct{}, 1)}
		r.watchers = append(r.watchers, w)
	}
	r.mu.Unlock()
	changed.broadcast()
	if err != nil {
		return nil, err
	}
	res := &logsv2.ResolveResult{Sources: sources}
	if w != nil {
		events := make(chan logsv2.SourceEvent)
		res.Events = events
		go r.pump(pctx.Context, w, events)
	}
	return res, nil
}

// pump hands the events of a watcher to the session, in order, and closes the channel when the
// watcher is closed after its last event, or when the session ends.
func (r *Resolver) pump(ctx context.Context, w *watcher, out chan<- logsv2.SourceEvent) {
	defer func() {
		close(out)
		r.mu.Lock()
		w.done, w.queue = true, nil
		r.mu.Unlock()
		changed.broadcast()
	}()
	for {
		r.mu.Lock()
		var ev logsv2.SourceEvent
		have := len(w.queue) > 0
		if have {
			ev = w.queue[0]
		}
		closing := w.closing
		r.mu.Unlock()
		switch {
		case have:
			select {
			case out <- ev:
				r.mu.Lock()
				w.queue = w.queue[1:]
				r.mu.Unlock()
				changed.broadcast()
			case <-ctx.Done():
				return
			}
		case closing:
			return
		default:
			select {
			case <-w.wake:
			case <-ctx.Done():
				return
			}
		}
	}
}

// Send queues a change of the catalog for every session that watches, and returns at once; the
// session takes it in order. It fails the test when no session watches, as one that does not
// follow, or one that has ended, takes no event.
func (r *Resolver) Send(ev logsv2.SourceEvent) {
	r.t.Helper()
	r.mu.Lock()
	sent := 0
	for _, w := range r.watchers {
		if w.done || w.closing {
			continue
		}
		w.queue = append(w.queue, ev)
		select {
		case w.wake <- struct{}{}:
		default:
		}
		sent++
	}
	r.mu.Unlock()
	if sent == 0 {
		r.t.Fatalf("logtest: the resolver has no session that watches: a session takes events only while it follows")
	}
}

// Add reports a source that joined the catalog.
func (r *Resolver) Add(s logsv2.LogSource) {
	r.t.Helper()
	r.Send(logsv2.SourceEvent{Type: logsv2.SourceAdded, Source: s})
}

// Update reports a change of the source with the same ID.
func (r *Resolver) Update(s logsv2.LogSource) {
	r.t.Helper()
	r.Send(logsv2.SourceEvent{Type: logsv2.SourceUpdated, Source: s})
}

// Remove reports that a source left the catalog.
func (r *Resolver) Remove(id string) {
	r.t.Helper()
	r.Send(logsv2.SourceEvent{Type: logsv2.SourceRemoved, Source: logsv2.LogSource{ID: id}})
}

// CloseEvents closes the event channel of every watching session, after the events that were sent
// before it. The session goes on without a watch.
func (r *Resolver) CloseEvents() {
	r.mu.Lock()
	for _, w := range r.watchers {
		w.closing = true
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}
	r.mu.Unlock()
}

// Pending counts the events that were sent and no session has taken yet.
func (r *Resolver) Pending() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, w := range r.watchers {
		n += len(w.queue)
	}
	return n
}

// eventsClosed reports whether the event channel of every watcher is closed, and whether there
// is any.
func (r *Resolver) eventsClosed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, w := range r.watchers {
		if !w.done {
			return false
		}
	}
	return len(r.watchers) > 0
}
