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
