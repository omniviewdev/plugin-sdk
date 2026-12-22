package logsv2

import (
	"context"
	"fmt"
	"io"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	logging "github.com/omniviewdev/plugin-sdk/log"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
)

// mustHappen bounds the wait for something that has to happen. It only bounds a failure: no
// test outcome depends on it, because time in these tests is a fake clock that the test moves.
const mustHappen = 10 * time.Second

// signal wakes whoever waits for a condition on state that goroutines of the test change.
type signal struct {
	mu sync.Mutex
	ch chan struct{}
}

func newSignal() *signal { return &signal{ch: make(chan struct{})} }

func (s *signal) broadcast() {
	s.mu.Lock()
	close(s.ch)
	s.ch = make(chan struct{})
	s.mu.Unlock()
}

func (s *signal) await(t testing.TB, what string, cond func() bool) {
	t.Helper()
	deadline := time.NewTimer(mustHappen)
	defer deadline.Stop()
	for {
		s.mu.Lock()
		ch := s.ch
		s.mu.Unlock()
		if cond() {
			return
		}
		select {
		case <-ch:
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// fakeStream is a source's stream that a test feeds and ends. Feed never blocks.
type fakeStream struct {
	sig       *signal
	in        chan []byte
	mu        sync.Mutex
	endErr    error
	rest      []byte
	closed    chan struct{}
	closeOnce sync.Once
	isClosed  atomic.Bool
	hold      chan struct{} // when set, a Read that Close interrupts returns only once it is closed
}

func newFakeStream(sig *signal) *fakeStream {
	return &fakeStream{sig: sig, in: make(chan []byte, 4096), closed: make(chan struct{})}
}

// Feed adds lines to the stream.
func (s *fakeStream) Feed(lines ...string) {
	for _, l := range lines {
		s.in <- []byte(l + "\n")
	}
}

// FeedRaw adds bytes as they are.
func (s *fakeStream) FeedRaw(b []byte) { s.in <- b }

// End ends the stream after what was fed: io.EOF for a nil error, err otherwise.
func (s *fakeStream) End(err error) {
	s.mu.Lock()
	s.endErr = err
	s.mu.Unlock()
	close(s.in)
}

// Closed reports whether the SDK closed the stream.
func (s *fakeStream) Closed() bool { return s.isClosed.Load() }

func (s *fakeStream) Read(p []byte) (int, error) {
	if len(s.rest) > 0 {
		n := copy(p, s.rest)
		s.rest = s.rest[n:]
		return n, nil
	}
	select {
	case b, ok := <-s.in:
		if !ok {
			s.mu.Lock()
			err := s.endErr
			s.mu.Unlock()
			if err == nil {
				err = io.EOF
			}
			return 0, err
		}
		n := copy(p, b)
		s.rest = b[n:]
		return n, nil
	case <-s.closed:
		if s.hold != nil {
			<-s.hold
		}
		return 0, io.ErrClosedPipe
	}
}

func (s *fakeStream) Close() error {
	s.closeOnce.Do(func() {
		s.isClosed.Store(true)
		close(s.closed)
		s.sig.broadcast()
	})
	return nil
}

// fakeKind is the source kind of the tests: it records every opening and hands out streams.
type fakeKind struct {
	sig         *signal
	mu          sync.Mutex
	opens       map[string][]OpenRequest
	streams     map[string][]*fakeStream
	replayCalls map[string][]OpenRequest
	holds       map[string]chan struct{}
	order       []string
	// onOpen decides an opening; a nil reader and a nil error leave it to the default, a
	// fresh stream. attempt counts the source's openings from zero.
	onOpen func(ctx *types.PluginContext, req OpenRequest, attempt int) (io.ReadCloser, error)
	// count answers ReplayCount when the kind is built with one.
	count func(req OpenRequest) (int64, error)
}

func newFakeKind(sig *signal) *fakeKind {
	return &fakeKind{
		sig:         sig,
		opens:       map[string][]OpenRequest{},
		streams:     map[string][]*fakeStream{},
		replayCalls: map[string][]OpenRequest{},
		holds:       map[string]chan struct{}{},
	}
}

// holdClose makes the streams of a source slow to return from a read that a close
// interrupts: they return when the returned function is called.
func (k *fakeKind) holdClose(id string) (release func()) {
	ch := make(chan struct{})
	k.mu.Lock()
	k.holds[id] = ch
	k.mu.Unlock()
	return sync.OnceFunc(func() { close(ch) })
}

func (k *fakeKind) open(ctx *types.PluginContext, req OpenRequest) (io.ReadCloser, error) {
	k.mu.Lock()
	id := req.Ref.ID
	attempt := len(k.opens[id])
	k.opens[id] = append(k.opens[id], req)
	k.order = append(k.order, id)
	hook := k.onOpen
	k.mu.Unlock()
	k.sig.broadcast()
	if hook != nil {
		if rc, err := hook(ctx, req, attempt); rc != nil || err != nil {
			return rc, err
		}
	}
	s := newFakeStream(k.sig)
	k.mu.Lock()
	s.hold = k.holds[id]
	k.streams[id] = append(k.streams[id], s)
	k.mu.Unlock()
	k.sig.broadcast()
	return s, nil
}

func (k *fakeKind) replayCount(_ *types.PluginContext, req OpenRequest) (int64, error) {
	k.mu.Lock()
	k.replayCalls[req.Ref.ID] = append(k.replayCalls[req.Ref.ID], req)
	fn := k.count
	k.mu.Unlock()
	if fn == nil {
		return 0, ErrReplayUnknown
	}
	return fn(req)
}

func (k *fakeKind) opened(id string) []OpenRequest {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.opens[id])
}

// openOrder lists the source of every opening, in the order they came.
func (k *fakeKind) openOrder() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.order)
}

func (k *fakeKind) streamCount(id string) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.streams[id])
}

func (k *fakeKind) stream(id string, i int) *fakeStream {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.streams[id][i]
}

func (k *fakeKind) replayCalled(id string) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.replayCalls[id])
}

// recLine is a line as the recorder saw it, with its source from the batch's table.
type recLine struct {
	N      uint32
	Ref    SourceRef
	Text   string
	TS     int64
	Origin LogLineOrigin
	Level  LogLevel
	Replay bool
	Batch  int
}

// recorder consumes the output of a manager and checks the invariants of the wire as it goes.
type recorder struct {
	t       testing.TB
	sig     *signal
	mu      sync.Mutex
	frames  []StreamOutput
	table   map[uint32]SourceEntry
	lines   []recLine
	events  []Event
	state   map[string]SourceInfo
	batches int
}

func newRecorder(t testing.TB, sig *signal) *recorder {
	return &recorder{t: t, sig: sig, table: map[uint32]SourceEntry{}, state: map[string]SourceInfo{}}
}

func (r *recorder) run(out <-chan StreamOutput) {
	for o := range out {
		r.record(o)
	}
}

func (r *recorder) record(o StreamOutput) {
	r.mu.Lock()
	r.frames = append(r.frames, o)
	if b := o.Batch; b != nil {
		r.batches++
		if len(b.Lines) == 0 || len(b.Lines) > MaxBatchLines {
			r.t.Errorf("a batch holds %d lines", len(b.Lines))
		}
		size := 0
		for i := range b.Lines {
			size += len(b.Lines[i].Content)
		}
		if size > MaxBatchBytes && len(b.Lines) > 1 {
			r.t.Errorf("a batch of %d lines holds %d bytes of content", len(b.Lines), size)
		}
		for _, e := range b.Sources {
			if _, dup := r.table[e.N]; dup {
				r.t.Errorf("n %d is described twice", e.N)
			}
			r.table[e.N] = e
		}
		for i := range b.Lines {
			l := &b.Lines[i]
			e, ok := r.table[l.N]
			if !ok {
				r.t.Errorf("a line uses n %d before its entry", l.N)
			}
			r.lines = append(r.lines, recLine{
				N: l.N, Ref: e.Ref, Text: string(l.Content), TS: l.TimestampMicros, Origin: l.Origin,
				Level: l.Level, Replay: l.Replay, Batch: r.batches,
			})
		}
	}
	if ev := o.Event; ev != nil {
		r.events = append(r.events, *ev)
		if ev.Type == EventSourceState {
			r.state[ev.Source.Ref.ID] = ev.Source
		}
	}
	r.mu.Unlock()
	r.sig.broadcast()
}

func (r *recorder) stateOf(id string) (SourceInfo, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	info, ok := r.state[id]
	return info, ok
}

// entry returns the table entry that a batch gave an n.
func (r *recorder) entry(n uint32) SourceEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.table[n]
}

func (r *recorder) allLines() []recLine {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.lines)
}

// texts returns the text of the lines of one source, system lines included.
func (r *recorder) texts(id string) []string {
	var out []string
	for _, l := range r.allLines() {
		if l.Ref.ID == id {
			out = append(out, l.Text)
		}
	}
	return out
}

func (r *recorder) eventsOf(t EventType) []Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Event
	for _, e := range r.events {
		if e.Type == t {
			out = append(out, e)
		}
	}
	return out
}

func (r *recorder) batchCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.batches
}

// rig mounts a real manager on a fake clock with a recording consumer of its output.
type rig struct {
	t      testing.TB
	sig    *signal
	clock  *timeutil.FakeClock
	m      *Manager
	kind   *fakeKind
	rec    *recorder
	events chan SourceEvent
	in     chan StreamInput
	rawOut <-chan StreamOutput
	lease  *fakeLease
	// cancelStream ends the rig's stream, as a host that drops it does.
	cancelStream context.CancelFunc
	recorderOn   atomic.Bool

	mu       sync.Mutex
	initial  []LogSource
	requests []ResolveRequest
	failWith error
	session  string
}

type rigConfig struct {
	ceiling     int32
	replayCount bool
	noRecorder  bool
	noStream    bool
	jitter      func(time.Duration) time.Duration
}

type rigOption func(*rigConfig)

func withCeiling(n int32) rigOption { return func(c *rigConfig) { c.ceiling = n } }
func withReplayCount() rigOption    { return func(c *rigConfig) { c.replayCount = true } }

// withJitter spreads reconnect delays; the default leaves them as they are.
func withJitter(fn func(time.Duration) time.Duration) rigOption {
	return func(c *rigConfig) { c.jitter = fn }
}

// withoutRecorder leaves the output unread until the test starts a recorder.
func withoutRecorder() rigOption { return func(c *rigConfig) { c.noRecorder = true } }

// withoutStream leaves the manager without an open stream, for a test that carries the output
// on one of its own: a manager has one stream, and a second is refused.
func withoutStream() rigOption { return func(c *rigConfig) { c.noStream = true } }

// src is a source of the tests: one container whose id, label and pod are id.
func src(id string, rank int64, mods ...func(*LogSource)) LogSource {
	s := LogSource{
		ID: id, Kind: "container", Label: id,
		Labels:  map[string]string{"pod": id, "container": "c", "node": "n1"},
		Rank:    []int64{rank},
		Default: true, Instance: "i-" + id,
	}
	for _, m := range mods {
		m(&s)
	}
	return s
}

func withInstance(v string) func(*LogSource) { return func(s *LogSource) { s.Instance = v } }
func notDefault(s *LogSource)                { s.Default = false }

func newRig(t testing.TB, sources []LogSource, opts ...rigOption) *rig {
	t.Helper()
	cfg := rigConfig{}
	for _, o := range opts {
		o(&cfg)
	}
	sig := newSignal()
	r := &rig{
		t: t, sig: sig, clock: timeutil.NewFakeClock(), kind: newFakeKind(sig),
		events: make(chan SourceEvent), in: make(chan StreamInput), initial: sources,
	}
	jitter := cfg.jitter
	if jitter == nil {
		jitter = func(d time.Duration) time.Duration { return d }
	}
	kind := SourceKind{Open: r.kind.open}
	if cfg.replayCount {
		kind.ReplayCount = r.kind.replayCount
	}
	r.lease = &fakeLease{returned: make(chan struct{})}
	m, err := NewManager(ManagerConfig{
		Logger: logging.NewNop(),
		Resources: map[string]LogResource{"workload": {
			Resolve:      r.resolve,
			Dimensions:   []SourceDimension{{Key: "pod", Label: "Pod"}, {Key: "container", Label: "Container"}, {Key: "node", Label: "Node"}},
			LimitCeiling: cfg.ceiling,
			Options: []LogOption{
				{Kind: OptionSince, Label: "Since"}, {Kind: OptionPrevious, Label: "Previous container"}, {Kind: OptionTail, Label: "Tail"},
			},
		}},
		Kinds:  map[string]SourceKind{"container": kind},
		Clock:  r.clock,
		Jitter: jitter,
	})
	if err != nil {
		t.Fatal(err)
	}
	m.BindConnectionContextProvider(r.lease)
	r.m = m
	ctx, cancel := context.WithCancel(context.Background())
	r.cancelStream = cancel
	r.rec = newRecorder(t, sig)
	if !cfg.noStream {
		out, streamErr := m.Stream(ctx, r.in)
		if streamErr != nil {
			t.Fatal(streamErr)
		}
		if !cfg.noRecorder {
			go r.rec.run(out)
		} else {
			r.rawOut = out
		}
	}
	t.Cleanup(func() {
		cancel()
		if cfg.noRecorder && !cfg.noStream && !r.recorderOn.Load() {
			go r.rec.run(r.rawOut) // so that the sessions can say how they ended
		}
		// A session whose consumer is gone waits, as it ends, for a grace that the fake clock
		// measures. It passes while Close waits, so that a test that failed does not hang here.
		closed := make(chan struct{})
		go func() {
			defer close(closed)
			m.Close()
		}()
		deadline := time.NewTimer(mustHappen)
		defer deadline.Stop()
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-closed:
				return
			case <-deadline.C:
				t.Error("timed out waiting for the manager to close")
				return
			case <-tick.C:
				r.clock.Advance(endGrace)
			}
		}
	})
	return r
}

// startRecorder reads the output of a rig built withoutRecorder.
func (r *rig) startRecorder() {
	r.recorderOn.Store(true)
	go r.rec.run(r.rawOut)
}

func (r *rig) resolve(_ *types.PluginContext, req ResolveRequest) (*ResolveResult, error) {
	r.mu.Lock()
	r.requests = append(r.requests, req)
	initial := slices.Clone(r.initial)
	err := r.failWith
	r.mu.Unlock()
	if err != nil {
		return nil, err
	}
	res := &ResolveResult{Sources: initial}
	if req.Watch {
		res.Events = r.events
	}
	return res, nil
}

type startConfig struct {
	opts       CreateSessionOptions
	connection bool
}

type startOption func(*startConfig)

func withLimit(n int32) startOption { return func(c *startConfig) { c.opts.Limit = n } }
func withSelection(s SourceSelection) startOption {
	return func(c *startConfig) { c.opts.Selection = s }
}
func withFollow(f bool) startOption { return func(c *startConfig) { c.opts.Options.Follow = f } }
func withTail(budget int64) startOption {
	return func(c *startConfig) { c.opts.Options.TailBudget = budget }
}
func withSince(at time.Time) startOption {
	return func(c *startConfig) { c.opts.Options.SinceTime = &at }
}
func withPrevious() startOption { return func(c *startConfig) { c.opts.Options.Previous = true } }
func withReplayMarkers() startOption {
	return func(c *startConfig) { c.opts.Options.ReplayMarkers = true }
}

// withConnection opens the session on a configured connection, through the rig's lease.
func withConnection() startOption {
	return func(c *startConfig) {
		c.connection = true
		c.opts.Origins[0].Route = &resourcev2.AccessRoute{Connection: "c1"}
	}
}

// withOrigin opens the session on the origin with this resource ID.
func withOrigin(id string) startOption {
	return func(c *startConfig) { c.opts.Origins[0].ResourceID = id }
}

// start opens a following session on the one workload origin with the default selection.
func (r *rig) start(opts ...startOption) *Session {
	r.t.Helper()
	s, err := r.tryStart(opts...)
	if err != nil {
		r.t.Fatalf("create session: %v", err)
	}
	return s
}

func (r *rig) tryStart(opts ...startOption) (*Session, error) {
	cfg := startConfig{opts: CreateSessionOptions{
		Origins:   []SourceOrigin{{ResourceKey: "workload", ResourceID: "w1"}},
		Selection: DefaultSelection(),
		Options:   LogSessionOptions{Follow: true},
	}}
	for _, o := range opts {
		o(&cfg)
	}
	pc := types.NewPluginContext(context.Background(), "log", nil, nil, nil)
	if cfg.connection {
		pc.Connection = &types.Connection{ID: "c1"}
	}
	s, err := r.m.CreateSession(pc, cfg.opts)
	if err == nil {
		r.mu.Lock()
		r.session = s.ID
		r.mu.Unlock()
	}
	return s, err
}

func (r *rig) pctx() *types.PluginContext {
	return types.NewPluginContext(context.Background(), "log", nil, nil, nil)
}

// sched returns the scheduler of the rig's session.
func (r *rig) sched() *scheduler {
	r.t.Helper()
	r.mu.Lock()
	id := r.session
	r.mu.Unlock()
	r.m.mu.RLock()
	defer r.m.mu.RUnlock()
	sess := r.m.sessions[id]
	if sess == nil {
		r.t.Fatalf("no session %q", id)
	}
	return sess.sched
}

// send gives the session's scheduler a change of the catalog, and returns once it applied it.
func (r *rig) send(ev SourceEvent) {
	r.t.Helper()
	select {
	case r.events <- ev:
	case <-time.After(mustHappen):
		r.t.Fatal("the scheduler did not take a source event")
	}
	r.sync()
}

func (r *rig) add(s LogSource)    { r.t.Helper(); r.send(SourceEvent{Type: SourceAdded, Source: s}) }
func (r *rig) update(s LogSource) { r.t.Helper(); r.send(SourceEvent{Type: SourceUpdated, Source: s}) }
func (r *rig) remove(id string) {
	r.t.Helper()
	r.send(SourceEvent{Type: SourceRemoved, Source: LogSource{ID: id}})
}

// call runs fn in the scheduler's goroutine, as scheduler.call does, and fails the test when
// the scheduler has not taken it and answered within mustHappen: a scheduler that stalls
// fails its test instead of hanging the package.
func (r *rig) call(s *scheduler, fn func()) error {
	r.t.Helper()
	deadline := time.NewTimer(mustHappen)
	defer deadline.Stop()
	ran := make(chan struct{})
	select {
	case s.ctl <- msgCall{fn: func() { fn(); close(ran) }}:
	case <-s.stopped:
		return errSessionEnded
	case <-deadline.C:
		r.t.Fatal("the scheduler did not take a call")
	}
	select {
	case <-ran:
	case <-s.stopped:
		select {
		case <-ran:
		default:
			return errSessionEnded
		}
	case <-deadline.C:
		r.t.Fatal("the scheduler did not answer a call")
	}
	return nil
}

// sync returns once the scheduler has handled everything that was handed to it before and
// has armed its timer for what it knows: the second call is handled after the loop went
// round, which is where the timer is armed.
func (r *rig) sync() {
	r.t.Helper()
	for range 2 {
		if err := r.call(r.sched(), func() {}); err != nil {
			r.t.Fatalf("sync: %v", err)
		}
	}
}

// advance moves the fake clock, once the scheduler has armed its timers, and returns once
// the scheduler has handled the timers that this made due.
func (r *rig) advance(d time.Duration) {
	r.t.Helper()
	r.sync()
	r.clock.Advance(d)
	r.sync()
}

// flush waits for the recorder to see something, and lets a batch delay pass whenever the
// scheduler holds a batch that waits for one. The clock does not move while there is no such
// batch: how long a reader takes to be scheduled changes nothing that the test sees.
func (r *rig) flush(what string, done func() bool) {
	r.t.Helper()
	sched := r.sched()
	r.pollUntil(what, func() bool {
		if done() {
			return true
		}
		var pending bool
		// A session that ended holds no batch: what it queued reaches the recorder as it is.
		if r.call(sched, func() { _, pending = sched.batch.deadline() }) == nil && pending {
			r.advance(BatchDelay)
		}
		return false
	})
}

// flushUntil waits until a source has delivered n lines, moving the fake clock as flush does.
func (r *rig) flushUntil(id string, n int) {
	r.t.Helper()
	r.flush(fmt.Sprintf("%d lines of %s", n, id), func() bool { return len(r.rec.texts(id)) >= n })
}

// pollUntil waits for a condition on state that nothing announces, giving other goroutines the
// processor between looks.
func (r *rig) pollUntil(what string, cond func() bool) {
	r.t.Helper()
	deadline := time.Now().Add(mustHappen)
	for !cond() {
		if time.Now().After(deadline) {
			r.t.Fatalf("timed out waiting for %s", what)
		}
		runtime.Gosched()
	}
}

// waitPending waits until the scheduler holds n lines it has not yet sent in a batch. An event
// sends the batch that is being built, ahead of itself, so the lines are no longer pending once one
// comes: call it only when every source that is to open has been seen to open (the session is
// ready) and no change of the catalog is on its way.
func (r *rig) waitPending(n int) {
	r.t.Helper()
	deadline := time.Now().Add(mustHappen)
	for {
		var have int
		if err := r.call(r.sched(), func() { have = len(r.sched().batch.cur.Lines) }); err != nil {
			r.t.Fatalf("waitPending: %v", err)
		}
		if have >= n {
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("timed out waiting for %d pending lines, have %d", n, have)
		}
		runtime.Gosched()
	}
}

// allStates lists every state, removed included.
var allStates = []SourceState{
	StateAvailable, StateWaiting, StatePending, StateConnecting, StateStreaming,
	StateReconnecting, StateEnded, StateFailed, StateRemoved,
}

// info returns what the session knows of a source now.
func (r *rig) info(id string) SourceInfo {
	r.t.Helper()
	r.mu.Lock()
	sid := r.session
	r.mu.Unlock()
	page, err := r.m.ListSources(r.pctx(), sid, ListSourcesRequest{States: allStates, Limit: MaxPageSize})
	if err != nil {
		r.t.Fatal(err)
	}
	for _, info := range page.Sources {
		if info.Ref.ID == id {
			return info
		}
	}
	r.t.Fatalf("source %q is not in the catalog", id)
	return SourceInfo{}
}

// waitRetry waits until the scheduler has scheduled the next try of a source that reconnects,
// and returns how long from now it is due.
func (r *rig) waitRetry(id string) time.Duration {
	r.t.Helper()
	deadline := time.Now().Add(mustHappen)
	for {
		var at, now time.Time
		if err := r.call(r.sched(), func() {
			if e := r.sched().catalog[SourceRef{ID: id}]; e != nil {
				at = e.retryAt
			}
			now = r.clock.Now()
		}); err != nil {
			r.t.Fatalf("waitRetry: %v", err)
		}
		if !at.IsZero() {
			return at.Sub(now)
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("timed out waiting for %s to be scheduled for a retry", id)
		}
		runtime.Gosched()
	}
}

// state returns the state a source has now.
func (r *rig) state(id string) SourceState { r.t.Helper(); return r.info(id).State }

// updateSelection replaces the session's selection and limit.
func (r *rig) updateSelection(sel SourceSelection, limit int32) SelectionResult {
	r.t.Helper()
	r.mu.Lock()
	id := r.session
	r.mu.Unlock()
	res, err := r.m.UpdateSelection(r.pctx(), id, sel, limit)
	if err != nil {
		r.t.Fatalf("update selection: %v", err)
	}
	return res
}

func (r *rig) waitState(id string, want SourceState) {
	r.t.Helper()
	r.sig.await(r.t, fmt.Sprintf("source %s to be %v", id, want), func() bool {
		info, ok := r.rec.stateOf(id)
		return ok && info.State == want
	})
}

func (r *rig) waitOpens(id string, n int) {
	r.t.Helper()
	r.sig.await(r.t, fmt.Sprintf("%d openings of %s", n, id), func() bool { return len(r.kind.opened(id)) >= n })
}

func (r *rig) waitStreams(id string, n int) *fakeStream {
	r.t.Helper()
	r.sig.await(r.t, fmt.Sprintf("%d streams of %s", n, id), func() bool { return r.kind.streamCount(id) >= n })
	return r.kind.stream(id, n-1)
}

func (r *rig) waitClosed(s *fakeStream) {
	r.t.Helper()
	r.sig.await(r.t, "the stream to be closed", s.Closed)
}

// waitLines waits until a source has delivered n lines (system lines included), and
// returns their text.
func (r *rig) waitLines(id string, n int) []string {
	r.t.Helper()
	r.sig.await(r.t, fmt.Sprintf("%d lines of %s", n, id), func() bool { return len(r.rec.texts(id)) >= n })
	return r.rec.texts(id)
}

func (r *rig) waitEvent(what string, t EventType, n int) []Event {
	r.t.Helper()
	r.sig.await(r.t, what, func() bool { return len(r.rec.eventsOf(t)) >= n })
	return r.rec.eventsOf(t)
}

func (r *rig) snapshot() *Session {
	r.t.Helper()
	r.mu.Lock()
	id := r.session
	r.mu.Unlock()
	s, err := r.m.GetSession(r.pctx(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	return s
}

func (r *rig) summary() Summary { return r.snapshot().Summary }

// holders counts the sources that hold a slot.
func (r *rig) holders() int { return r.summary().Streaming }

// known reads a count of a summary that a manager of this SDK made, which knows every count; -1
// when the count is absent.
func known(p *int) int {
	if p == nil {
		return -1
	}
	return *p
}

// describeCounts describes the counts of a summary, which print as addresses when they are pointers.
func describeCounts(s Summary) string {
	return fmt.Sprintf("total %d selected %d streaming %d waiting %d pending %d failed %d",
		known(s.Total), known(s.Selected), s.Streaming, known(s.Waiting), known(s.Pending), known(s.Failed))
}

// facetValue is a value of a dimension with the number of sources that have it.
func facetValue(value string, n int) FacetValue { return FacetValue{Value: value, Count: &n} }

// describeFacetValues lists values with their counts, which print as addresses when they are pointers.
func describeFacetValues(values []FacetValue) string {
	parts := make([]string, len(values))
	for i, v := range values {
		parts[i] = fmt.Sprintf("%s=%d", v.Value, known(v.Count))
	}
	return fmt.Sprint(parts)
}

// timestamped builds a line that starts with an RFC 3339 timestamp.
func timestamped(sec int, nanos int, text string) string {
	return fmt.Sprintf("2026-01-01T00:00:%02d.%09dZ %s", sec, nanos, text)
}

func micros(sec int, nanos int) int64 {
	return time.Date(2026, 1, 1, 0, 0, sec, nanos, time.UTC).UnixMicro()
}

// fakeLease is the connection registry of the tests: it leases a connection for the length
// of a call and lets the test retire it.
type fakeLease struct {
	mu       sync.Mutex
	retire   context.CancelFunc
	entered  int
	returned chan struct{}
}

func (f *fakeLease) WithConnection(
	ctx context.Context, route resourcev2.AccessRoute, fn func(context.Context, types.Connection) error,
) error {
	bound, cancel := context.WithCancel(ctx)
	defer cancel()
	f.mu.Lock()
	f.retire = cancel
	f.entered++
	f.mu.Unlock()
	err := fn(bound, types.Connection{ID: route.Connection, Data: map[string]any{"configured": true}})
	close(f.returned)
	return err
}

// retireConnection retires the leased connection, as a stop of the connection does.
func (f *fakeLease) retireConnection() {
	f.mu.Lock()
	cancel := f.retire
	f.mu.Unlock()
	cancel()
}
