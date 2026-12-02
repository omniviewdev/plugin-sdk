package logtest

import (
	"context"
	"fmt"
	"maps"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	logging "github.com/omniviewdev/plugin-sdk/log"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	logsv2 "github.com/omniviewdev/plugin-sdk/pkg/v2/logs"
)

const (
	// WorkloadResource is the key of the resource a harness registers by default.
	WorkloadResource = "workload"
	// ContainerKind is the key of the source kind a harness registers by default, and the kind of
	// the sources that Container builds.
	ContainerKind = "container"
	// closeStep is how far the fake clock jumps while the manager closes: further than any grace
	// or delay the SDK waits for, so that a session whose consumer is gone ends at once.
	closeStep = time.Minute
)

// Harness runs the real logsv2.Manager on a fake clock, with one session at a time, and records
// what the session sends. It is built by New and closed by the cleanup of the test.
//
// By default the manager serves the resource WorkloadResource, whose sources come from Resolver
// and whose kind ContainerKind is Kind. WithResource and WithKind register the plugin author's own
// code beside them, or instead of them.
type Harness struct {
	// Clock is the clock of the manager. Nothing but Advance and FlushLines moves it.
	Clock *timeutil.FakeClock
	// Manager is the manager under test.
	Manager *logsv2.Manager
	// Resolver lists the sources of the default resource.
	Resolver *Resolver
	// Kind opens the sources of the default kind.
	Kind *Kind

	t       testing.TB
	timeout time.Duration
	rec     *recorder
	in      chan logsv2.StreamInput
	stop    chan struct{}

	mu      sync.Mutex
	session string
}

// Option configures New.
type Option func(*config)

type config struct {
	sources   []logsv2.LogSource
	ceiling   int32
	resources map[string]logsv2.LogResource
	kinds     map[string]logsv2.SourceKind
	jitter    func(time.Duration) time.Duration
	timeout   time.Duration
}

// WithSources sets the sources the default resolver lists.
func WithSources(sources ...logsv2.LogSource) Option {
	return func(c *config) { c.sources = append(c.sources, sources...) }
}

// WithLimitCeiling sets the highest limit the default resource accepts; zero is the SDK's ceiling.
func WithLimitCeiling(n int32) Option { return func(c *config) { c.ceiling = n } }

// WithResource registers a resource of the author's, or replaces the default one when the key is
// WorkloadResource.
func WithResource(key string, r logsv2.LogResource) Option {
	return func(c *config) { c.resources[key] = r }
}

// WithKind registers a source kind of the author's, or replaces the default one when the key is
// ContainerKind.
func WithKind(key string, k logsv2.SourceKind) Option {
	return func(c *config) { c.kinds[key] = k }
}

// WithTimeout sets how long, in real time, a wait helper gives something that has to happen before
// it fails the test; the default is ten seconds. Nothing a test asserts depends on it.
func WithTimeout(d time.Duration) Option { return func(c *config) { c.timeout = d } }

// WithJitter spreads the delay of a reconnect. The default leaves delays as they are, so that a
// test knows when a retry is due.
func WithJitter(fn func(time.Duration) time.Duration) Option {
	return func(c *config) { c.jitter = fn }
}

// Container builds a source of the default kind: one container whose id, label and pod are id. It
// is in the default rule and has an instance, so it can be opened. rank orders the sources that
// compete for slots; the mods change what the helper made.
func Container(id string, rank int64, mods ...func(*logsv2.LogSource)) logsv2.LogSource {
	s := logsv2.LogSource{
		ID: id, Kind: ContainerKind, Label: id,
		Labels:  map[string]string{"pod": id, "container": "c", "node": "n1"},
		Rank:    []int64{rank},
		Default: true, Instance: "i-" + id,
	}
	for _, m := range mods {
		m(&s)
	}
	return s
}

// WithInstance gives a source an instance; an empty one cannot be opened yet.
func WithInstance(v string) func(*logsv2.LogSource) {
	return func(s *logsv2.LogSource) { s.Instance = v }
}

// NotDefault takes a source out of the default rule.
func NotDefault(s *logsv2.LogSource) { s.Default = false }

// New builds a harness around a manager that has no session yet and has its stream open: the
// output of every session goes to the harness's records. The cleanup of the test closes the
// manager.
func New(t testing.TB, opts ...Option) *Harness {
	t.Helper()
	cfg := config{resources: map[string]logsv2.LogResource{}, kinds: map[string]logsv2.SourceKind{}, timeout: mustHappen}
	for _, o := range opts {
		o(&cfg)
	}
	h := &Harness{
		t: t, timeout: cfg.timeout, Clock: timeutil.NewFakeClock(), Kind: NewKind(), rec: newRecorder(t),
		in: make(chan logsv2.StreamInput), stop: make(chan struct{}),
	}
	h.Resolver = NewResolver(t, cfg.sources...)
	resources := map[string]logsv2.LogResource{WorkloadResource: {
		Resolve:      h.Resolver.Resolve,
		Dimensions:   []logsv2.SourceDimension{{Key: "pod", Label: "Pod"}, {Key: "container", Label: "Container"}, {Key: "node", Label: "Node"}},
		LimitCeiling: cfg.ceiling,
		Options: []logsv2.LogOption{
			{Kind: logsv2.OptionSince, Label: "Since"}, {Kind: logsv2.OptionPrevious, Label: "Previous container"},
			{Kind: logsv2.OptionTail, Label: "Tail"},
		},
	}}
	maps.Copy(resources, cfg.resources)
	kinds := map[string]logsv2.SourceKind{ContainerKind: h.Kind.SourceKind()}
	maps.Copy(kinds, cfg.kinds)
	jitter := cfg.jitter
	if jitter == nil {
		jitter = func(d time.Duration) time.Duration { return d }
	}
	m, err := logsv2.NewManager(logsv2.ManagerConfig{
		Logger: logging.NewNop(), Resources: resources, Kinds: kinds, Clock: h.Clock, Jitter: jitter,
	})
	if err != nil {
		t.Fatalf("logtest: the manager refused its registration: %v", err)
	}
	h.Manager = m
	ctx, cancel := context.WithCancel(context.Background())
	out, err := m.Stream(ctx, h.in)
	if err != nil {
		cancel()
		t.Fatalf("logtest: opening the stream: %v", err)
	}
	recorded := make(chan struct{})
	go func() {
		defer close(recorded)
		h.rec.run(out, h.stop)
	}()
	t.Cleanup(func() {
		cancel()
		// A session whose consumer is gone waits, as it ends, for a grace that the fake clock
		// measures. The clock passes while Close waits, so that a test that failed does not hang here.
		closed := make(chan struct{})
		go func() {
			tick := time.NewTicker(time.Millisecond)
			defer tick.Stop()
			for {
				select {
				case <-closed:
					return
				case <-tick.C:
					h.Clock.Advance(closeStep)
				}
			}
		}()
		// The consumer keeps reading, so that a session can say how it ended.
		go func() {
			for {
				select {
				case <-closed:
					return
				case <-out:
				}
			}
		}()
		close(h.stop)
		<-recorded
		m.Close()
		close(closed)
	})
	return h
}

// SessionOption configures Start.
type SessionOption func(*logsv2.CreateSessionOptions)

// WithLimit sets how many sources stream at once; zero is the SDK's default.
func WithLimit(n int32) SessionOption { return func(o *logsv2.CreateSessionOptions) { o.Limit = n } }

// WithSelection sets the selection the session starts with; the default is logsv2.DefaultSelection.
func WithSelection(s logsv2.SourceSelection) SessionOption {
	return func(o *logsv2.CreateSessionOptions) { o.Selection = s }
}

// WithFollow says whether the session follows: keeps its streams open and watches the catalog. The
// default is true.
func WithFollow(f bool) SessionOption {
	return func(o *logsv2.CreateSessionOptions) { o.Options.Follow = f }
}

// WithTail sets the tail budget of the session.
func WithTail(budget int64) SessionOption {
	return func(o *logsv2.CreateSessionOptions) { o.Options.TailBudget = budget }
}

// WithSince asks for the lines since a time.
func WithSince(at time.Time) SessionOption {
	return func(o *logsv2.CreateSessionOptions) { o.Options.SinceTime = &at }
}

// WithPrevious asks for the previous instance of every source.
func WithPrevious() SessionOption {
	return func(o *logsv2.CreateSessionOptions) { o.Options.Previous = true }
}

// WithReplayMarkers asks for replay markers.
func WithReplayMarkers() SessionOption {
	return func(o *logsv2.CreateSessionOptions) { o.Options.ReplayMarkers = true }
}

// OnResource opens the session on another resource than the default one.
func OnResource(key, id string) SessionOption {
	return func(o *logsv2.CreateSessionOptions) {
		o.Origins = []logsv2.SourceOrigin{{ResourceKey: key, ResourceID: id}}
	}
}

// Start opens a following session on the default resource with the default selection, unless the
// options say otherwise, and fails the test if it cannot. A harness has one session.
func (h *Harness) Start(opts ...SessionOption) *logsv2.Session {
	h.t.Helper()
	s, err := h.TryStart(opts...)
	if err != nil {
		h.t.Fatalf("logtest: creating the session: %v", err)
	}
	return s
}

// TryStart is Start for a test of the creation itself: it returns the error. A creation that
// fails leaves the harness without a session.
func (h *Harness) TryStart(opts ...SessionOption) (*logsv2.Session, error) {
	h.t.Helper()
	h.mu.Lock()
	had := h.session
	h.mu.Unlock()
	if had != "" {
		h.t.Fatalf("logtest: the harness has a session (%s) already: it has one", had)
	}
	o := logsv2.CreateSessionOptions{
		Origins:   []logsv2.SourceOrigin{{ResourceKey: WorkloadResource, ResourceID: "w1"}},
		Selection: logsv2.DefaultSelection(),
		Options:   logsv2.LogSessionOptions{Follow: true},
	}
	for _, opt := range opts {
		opt(&o)
	}
	s, err := h.Manager.CreateSession(h.pctx(), o)
	if err != nil {
		return nil, err
	}
	h.mu.Lock()
	h.session = s.ID
	h.mu.Unlock()
	return s, nil
}

func (h *Harness) pctx() *types.PluginContext {
	return types.NewPluginContext(context.Background(), "log", nil, nil, nil)
}

// SessionID is the ID of the session, empty before Start.
func (h *Harness) SessionID() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.session
}

func (h *Harness) id() string {
	h.t.Helper()
	id := h.SessionID()
	if id == "" {
		h.t.Fatalf("logtest: the harness has no session: call Start first")
	}
	return id
}

// UpdateSelection replaces the selection of the session, and its limit unless it is zero.
func (h *Harness) UpdateSelection(sel logsv2.SourceSelection, limit int32) logsv2.SelectionResult {
	h.t.Helper()
	res, err := h.Manager.UpdateSelection(h.pctx(), h.id(), sel, limit)
	if err != nil {
		h.fatalf("updating the selection: %v", err)
	}
	return res
}

// Sources pages the catalog of the session.
func (h *Harness) Sources(req logsv2.ListSourcesRequest) *logsv2.SourcePage {
	h.t.Helper()
	page, err := h.Manager.ListSources(h.pctx(), h.id(), req)
	if err != nil {
		h.t.Fatalf("logtest: listing the sources: %v", err)
	}
	return page
}

// allStates lists every state, removed included.
var allStates = []logsv2.SourceState{
	logsv2.StateAvailable, logsv2.StateWaiting, logsv2.StatePending, logsv2.StateConnecting, logsv2.StateStreaming,
	logsv2.StateReconnecting, logsv2.StateEnded, logsv2.StateFailed, logsv2.StateRemoved,
}

// Source returns what the session knows of a source now, whatever its state; it fails the test for
// a source the catalog does not hold.
func (h *Harness) Source(id string) logsv2.SourceInfo {
	h.t.Helper()
	info, ok := h.lookup(id)
	if !ok {
		h.fatalf("source %q is not in the catalog", id)
	}
	return info
}

func (h *Harness) lookup(id string) (logsv2.SourceInfo, bool) {
	page, err := h.Manager.ListSources(h.pctx(), h.id(), logsv2.ListSourcesRequest{States: allStates, Limit: logsv2.MaxPageSize})
	if err != nil {
		h.t.Fatalf("logtest: listing the sources: %v", err)
	}
	for _, info := range page.Sources {
		if info.Ref.ID == id {
			return info, true
		}
	}
	return logsv2.SourceInfo{}, false
}

// State returns the state a source has now.
func (h *Harness) State(id string) logsv2.SourceState { h.t.Helper(); return h.Source(id).State }

// Snapshot returns a snapshot of the session.
func (h *Harness) Snapshot() *logsv2.Session {
	h.t.Helper()
	s, err := h.Manager.GetSession(h.pctx(), h.id())
	if err != nil {
		h.t.Fatalf("logtest: reading the session: %v", err)
	}
	return s
}

// Summary returns the counts of the session now.
func (h *Harness) Summary() logsv2.Summary { h.t.Helper(); return h.Snapshot().Summary }

// Close closes the session, as the host does when its view goes away.
func (h *Harness) Close() {
	h.t.Helper()
	if err := h.Manager.CloseSession(h.pctx(), h.id()); err != nil {
		h.t.Fatalf("logtest: closing the session: %v", err)
	}
}

// Sync returns once the scheduler of the session has handled everything handed to it before, and
// has armed its timers for what it knows. It does nothing for a session that was closed.
func (h *Harness) Sync() {
	h.t.Helper()
	id := h.id()
	for range 2 {
		if _, err := h.Manager.GetSession(h.pctx(), id); err != nil {
			if resourcev2.ErrorCode(err) == "NOT_FOUND" {
				return
			}
			h.t.Fatalf("logtest: sync: %v", err)
		}
	}
}

// Advance moves the fake clock by d, once the scheduler has armed its timers, and returns once
// the scheduler has handled the timers that this made due.
func (h *Harness) Advance(d time.Duration) {
	h.t.Helper()
	h.Sync()
	h.Clock.Advance(d)
	h.Sync()
}

// FlushLines moves the fake clock in steps of logsv2.BatchDelay until the source has delivered n
// lines, system lines included. The clock moves as far as that takes: use WaitLines for a source
// whose lines are due without time passing.
func (h *Harness) FlushLines(id string, n int) []string {
	h.t.Helper()
	for range 2000 {
		if got := h.rec.texts(id); len(got) >= n {
			return got
		}
		h.Advance(logsv2.BatchDelay)
		runtime.Gosched()
	}
	h.fatalf("source %q delivered %d of %d lines after the clock moved 40 s", id, len(h.rec.texts(id)), n)
	return nil
}

// Send reports a change of the catalog through the default resolver and returns once the session
// has taken and handled it.
func (h *Harness) Send(ev logsv2.SourceEvent) {
	h.t.Helper()
	h.Resolver.Send(ev)
	h.await("the session to take the source event", func() bool { return h.Resolver.Pending() == 0 })
	h.Sync()
}

// Add reports a source that joined the catalog, and returns once the session handled it.
func (h *Harness) Add(s logsv2.LogSource) {
	h.t.Helper()
	h.Send(logsv2.SourceEvent{Type: logsv2.SourceAdded, Source: s})
}

// Update reports a change of a source, and returns once the session handled it.
func (h *Harness) Update(s logsv2.LogSource) {
	h.t.Helper()
	h.Send(logsv2.SourceEvent{Type: logsv2.SourceUpdated, Source: s})
}

// Remove reports that a source left the catalog, and returns once the session handled it.
func (h *Harness) Remove(id string) {
	h.t.Helper()
	h.Send(logsv2.SourceEvent{Type: logsv2.SourceRemoved, Source: logsv2.LogSource{ID: id}})
}

// CloseEvents closes the event channel of the default resolver, after the events sent before it,
// and returns once the session handled it.
func (h *Harness) CloseEvents() {
	h.t.Helper()
	h.Resolver.CloseEvents()
	h.await("the event channel of the resolver to close", h.Resolver.eventsClosed)
	h.Sync()
}

// Lines returns every line the session sent, in order, with its source.
func (h *Harness) Lines() []Line { return h.rec.allLines() }

// Texts returns the text of the lines of one source, system lines ("ended: ...") included.
func (h *Harness) Texts(id string) []string { return h.rec.texts(id) }

// Batches returns the batches the session sent, in order.
func (h *Harness) Batches() []Batch { return h.rec.batchList() }

// Events returns the events of a type that the session sent, in order.
func (h *Harness) Events(t logsv2.EventType) []logsv2.Event { return h.rec.eventsOf(t) }

// LastState returns the last state event of a source, if there was one. A source that is only
// available, and was never selected, has none: use State for the state it has now.
func (h *Harness) LastState(id string) (logsv2.SourceInfo, bool) { return h.rec.stateOf(id) }

// LastSummary returns the counts of the last summary event, if there was one.
func (h *Harness) LastSummary() (logsv2.Summary, bool) {
	events := h.rec.eventsOf(logsv2.EventSummary)
	if len(events) == 0 {
		return logsv2.Summary{}, false
	}
	return events[len(events)-1].Summary, true
}

// Ended returns the event that ended the session, if it came.
func (h *Harness) Ended() (logsv2.Event, bool) {
	events := h.rec.eventsOf(logsv2.EventSessionEnded)
	if len(events) == 0 {
		return logsv2.Event{}, false
	}
	return events[0], true
}

// WaitUntil returns once cond holds, and fails the test, saying what was awaited and how the
// session looks, if it does not hold within ten seconds of real time. cond reads the harness:
// Lines, Texts, State, Summary and the rest. It runs often and on the goroutine of the test.
func (h *Harness) WaitUntil(what string, cond func() bool) {
	h.t.Helper()
	h.await(what, cond)
}

// WaitState waits until a source has told the state in an event.
func (h *Harness) WaitState(id string, want logsv2.SourceState) {
	h.t.Helper()
	h.await(fmt.Sprintf("source %s to report the state %s", id, StateName(want)), func() bool {
		info, ok := h.rec.stateOf(id)
		return ok && info.State == want
	})
}

// WaitOpens waits until the source has been opened n times.
func (h *Harness) WaitOpens(id string, n int) {
	h.t.Helper()
	h.await(fmt.Sprintf("%d openings of %s", n, id), func() bool { return len(h.Kind.Script(id).Opens()) >= n })
}

// WaitStreams waits until n streams of the source were opened, that is opened and not refused.
func (h *Harness) WaitStreams(id string, n int) {
	h.t.Helper()
	h.await(fmt.Sprintf("%d streams of %s", n, id), func() bool { return h.Kind.Script(id).Streams() >= n })
}

// WaitClosed waits until the SDK has closed the last stream of the source.
func (h *Harness) WaitClosed(id string) {
	h.t.Helper()
	h.await(fmt.Sprintf("the last stream of %s to be closed", id), h.Kind.Script(id).Closed)
}

// WaitLines waits until the source has delivered n lines, system lines included, and returns
// their text. It does not move the clock: a line waits logsv2.BatchDelay of it for its batch, so a
// test that wants a line that is not due uses FlushLines.
func (h *Harness) WaitLines(id string, n int) []string {
	h.t.Helper()
	h.await(fmt.Sprintf("%d lines of %s", n, id), func() bool { return len(h.rec.texts(id)) >= n })
	return h.rec.texts(id)
}

// WaitEvent waits until the session has sent n events of the type, and returns them.
func (h *Harness) WaitEvent(t logsv2.EventType, n int) []logsv2.Event {
	h.t.Helper()
	h.await(fmt.Sprintf("%d events of type %d", n, t), func() bool { return len(h.rec.eventsOf(t)) >= n })
	return h.rec.eventsOf(t)
}

// WaitEnded waits for the event that ends the session, and returns it.
func (h *Harness) WaitEnded() logsv2.Event {
	h.t.Helper()
	h.await("the end of the session", func() bool { _, ok := h.Ended(); return ok })
	ev, _ := h.Ended()
	return ev
}

func (h *Harness) await(what string, cond func() bool) {
	h.t.Helper()
	changed.await(h.t, h.timeout, what, h.fail, cond)
}

// fail fails the test with a message and the state of the session.
func (h *Harness) fail(msg string) {
	h.t.Helper()
	h.t.Fatalf("logtest: %s\n%s", msg, h.describe())
}

func (h *Harness) fatalf(format string, args ...any) {
	h.t.Helper()
	h.fail(fmt.Sprintf(format, args...))
}

// describe says how the session looks, bounded in time: a scheduler that is stuck is the very
// reason a description is wanted.
func (h *Harness) describe() string {
	id := h.SessionID()
	if id == "" {
		return "the harness has no session"
	}
	out := make(chan string, 1)
	go func() {
		var b strings.Builder
		page, err := h.Manager.ListSources(h.pctx(), id, logsv2.ListSourcesRequest{States: allStates, Limit: logsv2.MaxPageSize})
		if err != nil {
			fmt.Fprintf(&b, "sources: %v\n", err)
		} else {
			fmt.Fprintf(&b, "sources:")
			for _, s := range page.Sources {
				fmt.Fprintf(&b, " %s=%s", s.Ref.ID, StateName(s.State))
			}
			b.WriteByte('\n')
		}
		if snap, err := h.Manager.GetSession(h.pctx(), id); err == nil {
			fmt.Fprintf(&b, "status %d, streaming %d, revision %d\n", snap.Status, snap.Summary.Streaming, snap.Summary.Revision)
		}
		fmt.Fprintf(&b, "%d lines in %d batches, %d events, openings %v", len(h.rec.allLines()), len(h.rec.batchList()),
			len(h.rec.eventsOf(logsv2.EventSourceState))+len(h.rec.eventsOf(logsv2.EventSummary)), h.Kind.OpenOrder())
		out <- b.String()
	}()
	select {
	case s := <-out:
		return "session " + id + ":\n" + s
	case <-time.After(time.Second):
		return "session " + id + ": it does not answer"
	}
}

// StateName names a source state: "waiting", "streaming" and so on.
func StateName(s logsv2.SourceState) string {
	names := map[logsv2.SourceState]string{
		logsv2.StateAvailable: "available", logsv2.StateWaiting: "waiting", logsv2.StatePending: "pending",
		logsv2.StateConnecting: "connecting", logsv2.StateStreaming: "streaming", logsv2.StateReconnecting: "reconnecting",
		logsv2.StateEnded: "ended", logsv2.StateFailed: "failed", logsv2.StateRemoved: "removed",
	}
	if n, ok := names[s]; ok {
		return n
	}
	return fmt.Sprintf("state(%d)", int(s))
}
