package logs_test

import (
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	logs "github.com/omniviewdev/plugin-sdk/pkg/v1/logs"
)

// slowRemoval is a sink that is still taking the first removal while the sources that the
// update cancelled return: it waits for the end of the session, which must not come.
type slowRemoval struct {
	*timeline
	once sync.Once
}

func (s *slowRemoval) OnEvent(sessionID string, event logs.LogStreamEvent) {
	s.timeline.OnEvent(sessionID, event)
	if event.Type != logs.StreamEventSourceRemoved {
		return
	}
	s.once.Do(func() {
		deadline := time.Now().Add(300 * time.Millisecond)
		for time.Now().Before(deadline) {
			if slices.ContainsFunc(s.events(), ended) {
				// What follows the end has happened too when this returns.
				time.Sleep(50 * time.Millisecond)
				return
			}
			time.Sleep(time.Millisecond)
		}
	})
}

func ended(e logs.LogStreamEvent) bool { return e.Type == logs.StreamEventStreamEnded }

// threeSources is a manager whose deployment resolves to three followed sources.
func threeSources(t *testing.T, sink logs.OutputSink) (*rig, []*tailLog) {
	sources := map[string]*tailLog{"a": newTailLog(), "b": newTailLog(), "c": newTailLog()}
	handler := logs.Handler{
		Plugin: "test", Resource: "pod",
		Handler: func(pctx *types.PluginContext, req logs.LogStreamRequest) (io.ReadCloser, error) {
			return sources[req.SourceID].open(pctx, req)
		},
	}
	resolve := func(
		*types.PluginContext, *resourcev2.Value, logs.SourceResolverOptions,
	) (*logs.SourceResolverResult, error) {
		found := []logs.LogSource{{ID: "a"}, {ID: "b"}, {ID: "c"}}
		return &logs.SourceResolverResult{Sources: found}, nil
	}
	r := newRig(t, map[string]logs.Handler{"test/pod": handler}, func(c *logs.ManagerConfig) {
		// A session that names no resource has the empty key.
		c.Resolvers = map[string]logs.SourceResolver{"deployment": resolve, "": resolve}
		c.Sink = sink
	})
	return r, []*tailLog{sources["a"], sources["b"], sources["c"]}
}

// removedBeforeTheEnd are the sources said to be removed before the session said it ended.
func removedBeforeTheEnd(items []timelineItem) string {
	var removed []string
	for _, it := range items {
		if it.event != nil && ended(*it.event) {
			break
		}
		if it.event != nil && it.event.Type == logs.StreamEventSourceRemoved {
			removed = append(removed, it.event.SourceID)
		}
	}
	slices.Sort(removed)
	return strings.Join(removed, " ")
}

// Every source that an update disables is said to be removed, and before the session says
// that it has ended, however soon the cancelled sources return.
func TestEveryDisabledSourceIsRemovedBeforeTheSessionEnds(t *testing.T) {
	follow := logs.LogSessionOptions{Follow: true}
	starts := map[string]func(*rig) (*logs.LogSession, error){
		"resource session": func(r *rig) (*logs.LogSession, error) { return r.openKey("deployment", follow), nil },
		"session without a resource": func(r *rig) (*logs.LogSession, error) {
			return r.mgr.CreateSession(r.ctx, logs.CreateSessionOptions{Options: follow})
		},
	}
	for name, start := range starts {
		t.Run(name, func(t *testing.T) {
			sink := &slowRemoval{timeline: newTimeline()}
			r, sources := threeSources(t, sink)
			r.tl = sink.timeline
			session, err := start(r)
			if err != nil {
				t.Fatal(err)
			}
			for _, src := range sources {
				waitOpen(t, src, 1)
			}
			if _, refused := r.mgr.UpdateSessionOptions(r.ctx, session.ID, enabled("none")); refused != nil {
				t.Fatal(refused)
			}
			items := r.tl.until(t, "the end of the session", hasEnded)
			if got := removedBeforeTheEnd(items); got != "a b c" {
				t.Fatalf("removed before the end = %q, want a b c; timeline: %s", got, describe(items))
			}
		})
	}
}

// A sink that fails while it takes a removal does not leave the session held open for good.
func TestASinkThatFailsOnARemovalDoesNotHoldTheSessionOpen(t *testing.T) {
	sink := &failingRemoval{timeline: newTimeline()}
	r, sources := threeSources(t, sink)
	r.tl = sink.timeline
	session := r.openKey("deployment", logs.LogSessionOptions{Follow: true})
	for _, src := range sources {
		waitOpen(t, src, 1)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("the sink did not fail")
			}
		}()
		_, _ = r.mgr.UpdateSessionOptions(r.ctx, session.ID, enabled("none"))
	}()
	r.tl.until(t, "the end of the session", hasEnded)
}

type failingRemoval struct{ *timeline }

func (s *failingRemoval) OnEvent(sessionID string, event logs.LogStreamEvent) {
	if event.Type == logs.StreamEventSourceRemoved {
		panic("sink failed")
	}
	s.timeline.OnEvent(sessionID, event)
}

func enabled(selection string) logs.LogSessionOptions {
	return logs.LogSessionOptions{Follow: true, Params: map[string]string{"enabled_sources": selection}}
}

func hasEnded(items []timelineItem) bool {
	return slices.ContainsFunc(items, func(it timelineItem) bool { return it.event != nil && ended(*it.event) })
}

// lateStart is a sink that is still taking the news that a source started while that
// source is removed.
type lateStart struct {
	*timeline
	taking  chan struct{} // closed when the news arrived
	release chan struct{} // closed when the remover has returned
	once    sync.Once
}

func (s *lateStart) OnEvent(sessionID string, event logs.LogStreamEvent) {
	if event.Type == logs.StreamEventSourceAdded && event.SourceID == "a" {
		s.once.Do(func() {
			close(s.taking)
			// A remover that waits for the news to be sent does not return before it: the bound is for it.
			select {
			case <-s.release:
			case <-time.After(300 * time.Millisecond):
			}
		})
	}
	s.timeline.OnEvent(sessionID, event)
}

// twoWatched is a manager whose deployment resolves to two followed sources and a watcher of
// them, over a sink that is slow to take that the first started.
func twoWatched(t *testing.T, sink *lateStart) (*rig, chan<- logs.SourceEvent) {
	sources := map[string]*tailLog{"a": newTailLog(), "b": newTailLog()}
	handler := logs.Handler{
		Plugin: "test", Resource: "pod",
		Handler: func(pctx *types.PluginContext, req logs.LogStreamRequest) (io.ReadCloser, error) {
			return sources[req.SourceID].open(pctx, req)
		},
	}
	watched := make(chan logs.SourceEvent)
	resolve := func(
		*types.PluginContext, *resourcev2.Value, logs.SourceResolverOptions,
	) (*logs.SourceResolverResult, error) { //nolint:unparam // It is a logs.SourceResolver.
		found := []logs.LogSource{{ID: "a"}, {ID: "b"}}
		return &logs.SourceResolverResult{Sources: found, Events: watched}, nil
	}
	r := newRig(t, map[string]logs.Handler{"test/pod": handler}, func(c *logs.ManagerConfig) {
		c.Resolvers = map[string]logs.SourceResolver{"deployment": resolve}
		c.Sink = sink
	})
	r.tl = sink.timeline
	return r, watched
}

// saidOf are the events that named the source, in order.
func saidOf(items []timelineItem, source string) []string {
	var out []string
	for _, it := range items {
		if it.event != nil && it.event.SourceID == source {
			out = append(out, it.event.Type.String())
		}
	}
	return out
}

func hasRemoval(events []logs.LogStreamEvent) bool {
	return slices.ContainsFunc(events, func(e logs.LogStreamEvent) bool { return e.Type == logs.StreamEventSourceRemoved })
}

// A source says that it started before it is said to be removed, or not at all.
func TestARemovedSourceIsNotAddedAgainByItsOwnStart(t *testing.T) {
	removers := map[string]func(*rig, string, chan<- logs.SourceEvent){
		"an update": func(r *rig, id string, _ chan<- logs.SourceEvent) {
			if _, err := r.mgr.UpdateSessionOptions(r.ctx, id, enabled("b")); err != nil {
				r.t.Error(err)
			}
		},
		"the watcher of its sources": func(r *rig, _ string, watched chan<- logs.SourceEvent) {
			watched <- logs.SourceEvent{Type: logs.SourceRemoved, Source: logs.LogSource{ID: "a"}}
			// The watcher takes the event before it says anything of it: it is given the time to.
			for i := 0; i < 100 && !hasRemoval(r.tl.events()); i++ {
				time.Sleep(time.Millisecond)
			}
		},
	}
	for name, remove := range removers {
		t.Run(name, func(t *testing.T) {
			sink := &lateStart{timeline: newTimeline(), taking: make(chan struct{}), release: make(chan struct{})}
			r, watched := twoWatched(t, sink)
			session := r.openKey("deployment", logs.LogSessionOptions{Follow: true, IncludeSourceEvents: true})
			<-sink.taking
			remove(r, session.ID, watched)
			close(sink.release)

			items := r.tl.until(t, "both events of a", func(items []timelineItem) bool { return len(saidOf(items, "a")) == 2 })
			want := []string{logs.StreamEventSourceAdded.String(), logs.StreamEventSourceRemoved.String()}
			if got := saidOf(items, "a"); !slices.Equal(got, want) {
				t.Fatalf("said of a = %v, want %v", got, want)
			}
		})
	}
}
