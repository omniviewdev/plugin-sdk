package logsv2

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
)

const (
	// SummaryInterval is the shortest time between two summary events of a session.
	SummaryInterval = 250 * time.Millisecond
	// MaxRemovedEntries is how many removed sources the catalog keeps; sources that the
	// selection includes are always kept.
	MaxRemovedEntries = 1000
	// endGrace is how long a session that ends waits for its consumer to take what is queued.
	endGrace = 2 * time.Second
	// maxQueuedFrames is how many frames may wait in the queue of a session before the events of
	// its sources are held back: the sources stay on the list of those that changed, which the
	// catalog bounds, and their events go when the queue has gone down.
	maxQueuedFrames = 64
)

var errSessionEnded = errors.New("log session has ended")

type schedulerConfig struct {
	manager   *Manager
	id        string
	ctx       context.Context
	cancel    context.CancelCauseFunc
	pctx      *types.PluginContext
	origin    SourceOrigin
	dims      []SourceDimension
	ceiling   int
	limit     int
	options   LogSessionOptions
	selection *matcher
	listed    *ResolveResult
	logger    logging.Logger
}

// finalState is the last picture of a session that has ended.
type finalState struct {
	session *Session
	view    *catalogView
}

// frame is a message of the output with the flow credit its lines hold.
type frame struct {
	out    StreamOutput
	credit int64
}

// msgCall runs a function on the scheduler's goroutine.
type msgCall struct{ fn func() }

// scheduler is the goroutine of one session. It owns the catalog, the selection, the state of
// every source, the resume points and the slots, and it is the only writer of the session's
// output. Resolver events, calls, readers' results and timers are messages to it; it never
// waits on its output, so a call to it never does either.
type scheduler struct {
	m       *Manager
	id      string
	ctx     context.Context
	cancel  context.CancelCauseFunc
	pctx    *types.PluginContext
	origin  SourceOrigin
	dims    []SourceDimension
	ceiling int
	options LogSessionOptions
	clock   timeutil.Clock
	jitter  func(time.Duration) time.Duration
	kinds   map[string]SourceKind
	log     logging.Logger
	sink    chan<- StreamOutput
	listed  *ResolveResult

	ctl     chan any // calls
	in      chan any // what the readers send
	events  <-chan SourceEvent
	done    chan struct{} // closed when the goroutine has finished with everything it held
	stopped chan struct{} // closed when calls are no longer served
	flow    *flow
	wg      sync.WaitGroup // the readers
	final   atomic.Pointer[finalState]

	createdAt     time.Time
	replayAccepts bool

	// Everything below belongs to the goroutine.
	catalog      map[SourceRef]*entry
	sel          *matcher
	limit        int
	revision     uint64
	status       SessionStatus
	counts       [stateCount]int
	nSelected    int
	dirty        []*entry
	summaryDirty bool
	nextSummary  time.Time
	view         *catalogView
	viewDirty    bool

	// catalogStopped is set when the resolver of a session that follows closed its events.
	catalogStopped bool

	waiting      waitHeap
	waitingPins  int
	holders      map[*entry]struct{}
	stoppingN    int
	startQueue   []*entry
	startSet     map[*entry]struct{}
	initializing bool
	readySent    bool
	bucket       startBucket
	nextGen      uint64
	nextN        uint32
	tabled       map[uint32]struct{}
	failed       map[*entry]struct{}
	failSeq      uint64
	permClass    string
	permRun      int
	// probeAt is when the open breaker next lets one waiting source through; zero when it is not
	// armed. probe is the source that was let through last.
	probeAt   time.Time
	probe     *entry
	transient string
	// breakerSeen is whether the breaker was open when the waiting sources were last told.
	breakerSeen bool

	removedQueue  []*entry
	pinnedRemoved map[*entry]struct{}

	batch   batcher
	outq    []frame
	outHead int
	// queuedSummary is the summary event that is in the queue and has not been sent, if there is one.
	queuedSummary *Event
	timerCh       <-chan time.Time
	timerAt       time.Time
	endCause      EndCause
	endMsg        string
}

func newScheduler(cfg schedulerConfig) *scheduler {
	m := cfg.manager
	s := &scheduler{
		m: m, id: cfg.id, ctx: cfg.ctx, cancel: cfg.cancel, pctx: cfg.pctx, origin: cfg.origin,
		dims: slices.Clone(cfg.dims), ceiling: cfg.ceiling, options: cfg.options,
		clock: m.clock, jitter: m.jitter, kinds: m.kinds, log: cfg.logger, sink: m.out, listed: cfg.listed,
		ctl: make(chan any, 16), in: make(chan any, 256),
		events: cfg.listed.Events, done: make(chan struct{}), stopped: make(chan struct{}),
		flow:      newFlow(flowBudget),
		createdAt: m.clock.Now(),
		catalog:   make(map[SourceRef]*entry), sel: cfg.selection, limit: cfg.limit, revision: 1,
		status:   SessionInitializing,
		holders:  make(map[*entry]struct{}),
		startSet: make(map[*entry]struct{}),
		tabled:   make(map[uint32]struct{}), failed: make(map[*entry]struct{}),
		pinnedRemoved: make(map[*entry]struct{}),
		viewDirty:     true,
	}
	s.bucket = newStartBucket()
	if cfg.options.ReplayMarkers {
		for _, k := range m.kinds {
			if k.ReplayCount != nil {
				s.replayAccepts = true
				break
			}
		}
	}
	return s
}

// call runs fn on the scheduler's goroutine and returns when it has run; it fails when the
// session has ended. fn must not block.
func (s *scheduler) call(fn func()) error {
	ran := make(chan struct{})
	select {
	case s.ctl <- msgCall{fn: func() { fn(); close(ran) }}:
	case <-s.stopped:
		return errSessionEnded
	}
	select {
	case <-ran:
		return nil
	case <-s.stopped:
		select {
		case <-ran:
			return nil
		default:
			return errSessionEnded
		}
	}
}

// run is the goroutine of the session.
func (s *scheduler) run() {
	defer s.finish()
	s.init()
	for {
		if s.afterChange() {
			return
		}
		timerCh := s.armTimer()
		select {
		case <-timerCh:
			s.onTimer()
			continue
		default:
		}
		out, head := s.outHeadChan()
		select {
		case <-s.ctx.Done():
			return
		case m := <-s.ctl:
			s.handleCtl(m)
		case m := <-s.in:
			s.handleIn(m)
		case ev, ok := <-s.events:
			s.handleEvent(ev, ok)
		case out <- head:
			s.popFrame()
		case <-timerCh:
			s.onTimer()
		}
	}
}

func (s *scheduler) handleCtl(m any) {
	if c, ok := m.(msgCall); ok {
		c.fn()
	}
}

func (s *scheduler) handleEvent(ev SourceEvent, ok bool) {
	if !ok {
		s.events = nil
		s.stopCatalog()
		return
	}
	s.applyEvent(ev)
}

// stopCatalog notes that the resolver closed its events, which a session that follows takes as
// the resolver giving up: the catalog is not followed any more, and the summary says so. A
// resolver also closes its events when its context ends, and the scheduler may see the close
// before it sees the end: that is no catalog that stopped. A session that does not follow
// asked for no events.
func (s *scheduler) stopCatalog() {
	if !s.options.Follow || s.ctx.Err() != nil || s.catalogStopped {
		return
	}
	s.catalogStopped = true
	s.summaryDirty = true
}

// init loads the catalog the resolver listed and gives the sources that are selected their
// first state. A source that is not within the bounds of a description is dropped, and the
// session says so once.
func (s *scheduler) init() {
	s.initializing = true
	dropped, firstID, firstProblem := 0, "", ""
	for _, src := range s.listed.Sources {
		if problem := sourceProblem(&src); problem != "" {
			if dropped == 0 {
				firstID, firstProblem = clip(src.ID), problem
			}
			dropped++
			continue
		}
		s.upsert(normalizeSource(src), "")
	}
	if dropped > 0 {
		s.log.Warnw(s.ctx, "dropped sources that the resolver described out of bounds",
			"dropped", dropped, "first_id", firstID, "first_problem", firstProblem)
	}
	s.applySelection()
	s.reconcile()
	s.initializing = false
	for _, e := range s.catalog {
		e.emitted, e.emittedValid = s.infoOf(e), true
	}
	for _, e := range s.dirty {
		e.dirty = false
	}
	s.dirty = nil
	s.summaryDirty = false
}

// afterChange settles what a message changed: it lets the open breaker arm its probe, tells the
// waiting sources when the breaker opened or closed, reports the sources whose state changed,
// the summary when its window allows, and the readiness and the end of the session. It
// reports whether the session has run out of work.
func (s *scheduler) afterChange() bool {
	s.settleProbe()
	s.syncBreaker()
	s.flushEntryEvents()
	s.checkReady()
	s.emitSummary()
	return s.checkComplete()
}

// ---------------------------------------------------------------------------------------
// catalog

// applyEvent applies a change of the catalog that the resolver reported. A source that is not
// within the bounds of a description is dropped, and an update that is out of bounds leaves the
// source as it was.
func (s *scheduler) applyEvent(ev SourceEvent) {
	switch ev.Type {
	case SourceAdded, SourceUpdated:
		if problem := sourceProblem(&ev.Source); problem != "" {
			s.log.Warnw(s.ctx, "dropped a source that the resolver described out of bounds",
				"id", clip(ev.Source.ID), "problem", problem)
			return
		}
		s.upsert(normalizeSource(ev.Source), cleanReason(ev.Reason))
	case SourceRemoved:
		if ev.Source.ID == "" {
			return
		}
		s.deliverQueued(ev.Source.ID)
		s.remove(ev.Source.ID, cleanReason(ev.Reason))
	}
	s.reconcile()
}

// deliverQueued handles what the readers had already handed the scheduler when a source is
// removed, so that what the source read comes ahead of the line that says it was removed. The
// removal stops the reader of the source, and the chunks of a reader that was stopped are dropped:
// without this the last lines of a pod that was deleted, which are the ones that say why, would be
// lost. Only the messages that are queued now are handled, in the order they came. A message of a
// reader never applies an event or runs a call, so nothing here can apply the removal again.
func (s *scheduler) deliverQueued(id string) {
	if e := s.catalog[SourceRef{ID: id}]; e == nil || e.run == nil {
		return
	}
	for n := len(s.in); n > 0; n-- {
		s.handleIn(<-s.in)
	}
}

// upsert puts a source in the catalog, or replaces the one with its ID.
func (s *scheduler) upsert(src LogSource, reason string) {
	ref := SourceRef{ID: src.ID}
	e, known := s.catalog[ref]
	if !known {
		e = newEntry(ref, src)
		s.catalog[ref] = e
		s.setState(e, StateAvailable)
		s.changedCatalog()
		s.setSelectedFor(e)
		s.place(e)
		return
	}
	revived := e.state == StateRemoved
	instanceChanged := e.src.Instance != src.Instance
	if sourceEqual(&e.src, &src) && !revived && !(e.state == StatePending && src.Instance != "") {
		return
	}
	if revived {
		e.evicted = false
		delete(s.pinnedRemoved, e)
		s.setState(e, StateAvailable)
	}
	rankChanged := !slices.Equal(e.src.Rank, src.Rank)
	e.src, e.text = src, searchText(&src)
	if rankChanged && e.heapIdx >= 0 {
		s.waiting.fix(e)
	}
	s.changedCatalog()
	s.touch(e)
	s.setSelectedFor(e)
	if instanceChanged {
		// The reason, empty or not, is the one of this instance: an earlier instance's is not shown for it.
		e.restartReason = reason
	}
	s.place(e)
	if instanceChanged && e.state == StateReconnecting {
		// The backoff waits for a stream of an instance that is gone: the new one opens at once.
		s.reopenNow(e)
	}
}

// remove takes a source out of the catalog. The entry stays, as a removed one, so that what
// the view holds of the source stays described; at most MaxRemovedEntries are kept, and the
// sources the selection includes always.
func (s *scheduler) remove(id, reason string) {
	e := s.catalog[SourceRef{ID: id}]
	if e == nil || e.state == StateRemoved {
		return
	}
	if e.run != nil {
		// What the opening of the source owes comes ahead of the line that says it was removed.
		s.writeOwed(e.run, 0, false)
	}
	if e.n != 0 {
		text := "removed"
		if reason != "" {
			text += ": " + reason
		}
		s.systemLine(e, LogLevelInfo, text)
	}
	s.release(e)
	if e.selected {
		e.selected = false
		s.nSelected--
	}
	s.clearFailure(e)
	s.setState(e, StateRemoved)
	s.changedCatalog()
	s.removedQueue = append(s.removedQueue, e)
	s.evictRemoved()
}

// evictRemoved forgets the oldest removed sources beyond the bound; pinned ones are kept.
func (s *scheduler) evictRemoved() {
	for s.counts[StateRemoved]-len(s.pinnedRemoved) > MaxRemovedEntries && len(s.removedQueue) > 0 {
		e := s.removedQueue[0]
		s.removedQueue[0] = nil
		s.removedQueue = s.removedQueue[1:]
		if e.state != StateRemoved || e.evicted {
			continue
		}
		if e.pinned {
			s.pinnedRemoved[e] = struct{}{}
			continue
		}
		e.evicted = true
		s.counts[StateRemoved]--
		delete(s.catalog, e.ref)
	}
	if len(s.removedQueue) == 0 {
		s.removedQueue = nil
	}
}

func (s *scheduler) changedCatalog() {
	s.revision++
	s.summaryDirty = true
	s.viewDirty = true
}

// ---------------------------------------------------------------------------------------
// selection

// updateSelection replaces the selection and, when limit is above zero, the limit.
func (s *scheduler) updateSelection(sel *matcher, limit int) SelectionResult {
	changed := false
	if limit > 0 {
		if l := min(limit, s.ceiling); l != s.limit {
			s.limit = l
			changed = true
		}
	}
	if !sel.equal(s.sel) {
		s.sel = sel
		changed = true
	}
	if changed {
		s.revision++
		s.summaryDirty = true
		s.viewDirty = true
		s.resetBreaker()
		s.applySelection()
		s.reconcile()
	}
	return SelectionResult{Revision: s.revision, Limit: int32(s.limit)}
}

// applySelection recomputes which sources the selection covers.
func (s *scheduler) applySelection() {
	for _, e := range s.catalog {
		s.setSelectedFor(e)
	}
	for e := range s.pinnedRemoved {
		if !s.sel.pinned(e.ref) {
			delete(s.pinnedRemoved, e)
			e.pinned = false
			s.removedQueue = append(s.removedQueue, e)
		}
	}
	s.evictRemoved()
}

// setSelectedFor applies the selection to one source.
func (s *scheduler) setSelectedFor(e *entry) {
	pinned := s.sel.pinned(e.ref)
	if e.state == StateRemoved {
		e.pinned = pinned
		return
	}
	s.setPinned(e, pinned)
	s.setSelected(e, s.sel.selected(e.ref, &e.src, e.text))
}

func (s *scheduler) setPinned(e *entry, pinned bool) {
	if e.pinned == pinned {
		return
	}
	if e.heapIdx >= 0 {
		if pinned {
			s.waitingPins++
		} else {
			s.waitingPins--
		}
	}
	e.pinned = pinned
	if e.heapIdx >= 0 {
		s.waiting.fix(e)
	}
	s.touch(e)
	if pinned && e.state == StateFailed {
		// A pin on a failed source asks for another try.
		s.clearFailure(e)
		s.setState(e, StateAvailable)
		s.place(e)
	}
}

func (s *scheduler) setSelected(e *entry, selected bool) {
	if e.selected == selected {
		return
	}
	e.selected = selected
	if selected {
		s.nSelected++
	} else {
		s.nSelected--
	}
	s.touch(e)
	if selected {
		s.place(e)
		return
	}
	s.release(e)
	s.clearFailure(e)
	s.setState(e, StateAvailable)
}

// place gives a source that holds no slot the state its selection and instance call for: not
// selected is available, selected and not openable is pending, and selected and openable
// waits for a slot. A failed source stays failed and an ended one stays ended until it
// is told to start again.
func (s *scheduler) place(e *entry) {
	switch {
	case e.state == StateRemoved:
	case !e.selected:
		if e.slot || e.run != nil {
			s.release(e)
		}
		s.clearFailure(e)
		s.setState(e, StateAvailable)
	case e.slot && e.run == nil && e.src.Instance == "":
		// Rule 6: a source without an instance holds no slot, even while it waits for its start
		// or its retry.
		s.release(e)
		s.setState(e, StatePending)
	case e.slot && !e.stopping, e.state == StateFailed:
	case e.state == StateEnded && (e.src.Instance == "" || e.src.Instance == e.openedInstance):
	case e.src.Instance == "":
		s.leaveQueues(e)
		s.setState(e, StatePending)
	default:
		s.setWaiting(e)
	}
}

// setWaiting puts a selected source without a slot in the queue of the waiting.
func (s *scheduler) setWaiting(e *entry) {
	s.setState(e, StateWaiting)
	if e.heapIdx < 0 {
		s.waiting.push(e)
		if e.pinned {
			s.waitingPins++
		}
	}
}

// leaveQueues takes a source out of the queue of the waiting and of the starts.
func (s *scheduler) leaveQueues(e *entry) {
	if e.heapIdx >= 0 {
		if e.pinned {
			s.waitingPins--
		}
		s.waiting.remove(e)
	}
	if e.queued {
		e.queued = false
		s.startQueue = slices.DeleteFunc(s.startQueue, func(o *entry) bool { return o == e })
	}
}

func (s *scheduler) clearFailure(e *entry) {
	if e.failCode == "" && e.failMsg == "" {
		return
	}
	e.failCode, e.failMsg = "", ""
	delete(s.failed, e)
}

// ---------------------------------------------------------------------------------------
// state, events and summary

func (s *scheduler) setState(e *entry, st SourceState) {
	if e.state == st {
		return
	}
	if e.state != 0 {
		s.counts[e.state]--
	}
	if e.state == StateEnded {
		e.endedMsg = ""
	}
	e.state = st
	s.counts[st]++
	s.touch(e)
}

// touch notes that a source changed: its state event is due, the summary is out of date and
// the view must be built again.
func (s *scheduler) touch(e *entry) {
	if !e.dirty {
		e.dirty = true
		s.dirty = append(s.dirty, e)
	}
	s.summaryDirty = true
	s.viewDirty = true
}

// breakerOpen reports whether repeated failures hold promotions back.
func (s *scheduler) breakerOpen() bool {
	return s.permRun >= BreakerThreshold || s.allReconnecting()
}

// allReconnecting reports whether every source that holds a slot is reconnecting.
func (s *scheduler) allReconnecting() bool {
	return s.counts[StateReconnecting] > 0 && s.counts[StateConnecting] == 0 && s.counts[StateStreaming] == 0
}

// resetBreaker gives the breaker a fresh start: no run of failures, no probe.
func (s *scheduler) resetBreaker() {
	s.permClass, s.permRun = "", 0
	s.probeAt, s.probe = time.Time{}, nil
}

// syncBreaker notes that the breaker opened or closed. The reason a source waits is the breaker
// while it is open and the limit otherwise, so the waiting sources are due an event, and the
// summary, which carries the class, is out of date.
func (s *scheduler) syncBreaker() {
	open := s.breakerOpen()
	if open == s.breakerSeen {
		return
	}
	s.breakerSeen = open
	for _, e := range s.waiting {
		s.touch(e)
	}
	s.summaryDirty = true
}

// infoOf describes a source as the session reports it.
func (s *scheduler) infoOf(e *entry) SourceInfo {
	info := SourceInfo{
		Ref: e.ref, Kind: e.src.Kind, Label: e.src.Label, Labels: e.src.Labels, Default: e.src.Default,
		State: e.state, FailureCode: e.failCode, FailureMessage: e.failMsg, EndedMessage: e.endedMsg,
		Selected: e.selected, Pinned: e.pinned,
	}
	if e.state == StateWaiting {
		info.WaitingReason = WaitingLimit
		if s.breakerOpen() {
			info.WaitingReason = WaitingBreaker
		}
	}
	return info
}

// flushEntryEvents reports the sources whose state changed. Only a selected source gets an
// event, or one that was when the stream last spoke of it: the view learns of the rest from
// the summary and the catalog calls. While more than maxQueuedFrames frames wait for the
// output the sources stay on the list, and the events come when the queue has gone down.
func (s *scheduler) flushEntryEvents() {
	n := 0
	for ; n < len(s.dirty) && len(s.outq)-s.outHead < maxQueuedFrames; n++ {
		e := s.dirty[n]
		e.dirty = false
		if e.evicted {
			continue
		}
		info := s.infoOf(e)
		if e.emittedValid && infoEqual(&e.emitted, &info) {
			continue
		}
		reported := e.emittedValid && e.emitted.Selected
		e.emitted, e.emittedValid = info, true
		if !e.selected && !reported {
			continue
		}
		s.emit(Event{Type: EventSourceState, Source: info})
	}
	s.dirty = append(s.dirty[:0], s.dirty[n:]...)
}

// summary counts the sources of the session. The scheduler knows every count.
func (s *scheduler) summary() Summary {
	return Summary{
		Total:    new(len(s.catalog) - s.counts[StateRemoved]),
		Selected: new(s.nSelected),
		Streaming: s.counts[StateConnecting] + s.counts[StateStreaming] +
			s.counts[StateReconnecting],
		Waiting:        new(s.counts[StateWaiting]),
		Pending:        new(s.counts[StatePending]),
		Failed:         new(s.counts[StateFailed]),
		FailureClass:   s.failureClass(),
		Limit:          int32(s.limit),
		Ceiling:        int32(s.ceiling),
		Revision:       s.revision,
		CatalogStopped: s.catalogStopped,
	}
}

// failureClass is the class of the failure that holds promotions back, or of the latest
// failed source.
func (s *scheduler) failureClass() string {
	if s.permRun >= BreakerThreshold {
		return s.permClass
	}
	if s.allReconnecting() && s.transient != "" {
		return s.transient
	}
	var latest *entry
	for e := range s.failed {
		if latest == nil || e.failSeq > latest.failSeq {
			latest = e
		}
	}
	if latest != nil {
		return latest.failCode
	}
	return ""
}

// emitSummary reports the counts once the catalog or the counts changed, at most once in
// SummaryInterval.
func (s *scheduler) emitSummary() {
	if !s.summaryDirty {
		return
	}
	now := s.clock.Now()
	if now.Before(s.nextSummary) {
		return
	}
	s.summaryDirty = false
	s.nextSummary = now.Add(SummaryInterval)
	s.pushSummary()
}

// pushSummary queues the summary in place of one that is still queued: a consumer that is behind
// needs the latest counts, not every picture on the way. It goes after the lines that came before it.
func (s *scheduler) pushSummary() {
	if s.queuedSummary != nil {
		for i := s.outHead; i < len(s.outq); i++ {
			if s.outq[i].out.Event == s.queuedSummary {
				s.outq = slices.Delete(s.outq, i, i+1)
				break
			}
		}
		s.queuedSummary = nil
	}
	s.emit(Event{Type: EventSummary, Summary: s.summary()})
	s.queuedSummary = s.outq[len(s.outq)-1].out.Event
}

// checkReady reports the session ready once every source given a slot at the start has
// opened, ended, failed or turned pending.
func (s *scheduler) checkReady() {
	if s.readySent {
		return
	}
	for e := range s.startSet {
		if !e.everOpened && (e.state == StateConnecting || e.state == StateReconnecting) {
			return
		}
	}
	s.readySent = true
	if s.status == SessionInitializing {
		s.status = SessionActive
	}
	s.emit(Event{Type: EventSessionReady})
}

// checkComplete reports whether a session that does not follow has run out of work: no source
// holds a slot or is about to, and none waits for one, so every selected source has ended,
// failed or is pending. Sources that wait behind an open breaker count as work that will not be
// done: a session that does not follow has no one to wait for the probes of the breaker, so it
// ends and says how many sources it did not read.
func (s *scheduler) checkComplete() bool {
	if s.options.Follow || !s.readySent {
		return false
	}
	if len(s.holders) > 0 || len(s.startQueue) > 0 {
		return false
	}
	msg := "Every source has finished."
	if n := s.waiting.Len(); n > 0 {
		if s.permRun < BreakerThreshold {
			return false // a slot is free, and the next promotion is theirs
		}
		verb := "sources were"
		if n == 1 {
			verb = "source was"
		}
		msg = fmt.Sprintf("%d %s not read: %d in a row failed with %s.", n, verb, s.permRun, s.permClass)
	}
	s.endCause, s.endMsg = EndCompleted, msg
	return true
}

// ---------------------------------------------------------------------------------------
// output

// emit queues an event after the lines that came before it.
func (s *scheduler) emit(ev Event) {
	s.sealBatch()
	s.push(frame{out: StreamOutput{SessionID: s.id, Event: &ev}})
}

func (s *scheduler) sealBatch() {
	if b, ok := s.batch.take(); ok {
		s.pushBatch(b)
	}
}

func (s *scheduler) pushBatch(b sealed) {
	batch := b.batch
	s.push(frame{out: StreamOutput{SessionID: s.id, Batch: &batch}, credit: b.credit})
}

func (s *scheduler) push(f frame) { s.outq = append(s.outq, f) }

// outHeadChan returns the channel to send the next queued frame on, or nil when none is.
func (s *scheduler) outHeadChan() (chan<- StreamOutput, StreamOutput) {
	if s.outHead >= len(s.outq) {
		return nil, StreamOutput{}
	}
	return s.sink, s.outq[s.outHead].out
}

// popFrame drops the frame that was just sent and gives its credit back.
func (s *scheduler) popFrame() {
	f := s.outq[s.outHead]
	if f.out.Event != nil && f.out.Event == s.queuedSummary {
		s.queuedSummary = nil
	}
	s.outq[s.outHead] = frame{}
	s.outHead++
	s.flow.release(f.credit)
	if s.outHead == len(s.outq) {
		s.outq, s.outHead = s.outq[:0], 0
	} else if s.outHead >= 64 && s.outHead*2 >= len(s.outq) {
		s.outq = append(s.outq[:0], s.outq[s.outHead:]...)
		s.outHead = 0
	}
}

// systemLine writes a lifecycle marker for a source in the order of its lines, under the n of
// its current instance, with the time it was written.
func (s *scheduler) systemLine(e *entry, level LogLevel, text string) {
	s.marker(e, s.numberFor(e), false, level, text, 0)
}

// marker writes a lifecycle line of a source under the n of one of its instances; replayTable
// says whether the lines of that instance carry the replay flag, for the entry of the n when
// this is its first line. It carries the timestamp ts, that of the line it goes ahead of, or, when
// ts is zero, the time it was written, on the session's clock: either way a viewer can place it.
func (s *scheduler) marker(e *entry, n uint32, replayTable bool, level LogLevel, text string, ts int64) {
	now := s.clock.Now()
	if ts == 0 {
		ts = now.UnixMicro()
	}
	s.addLine(e, n, LogLine{
		TimestampMicros: ts, Content: []byte(text), Level: level, Origin: LogLineOriginSystem,
	}, 0, replayTable, now)
}

// addLine appends a line of a source to the batch, describing the source's n when this is
// the first line that uses it. credit is the flow credit its reader acquired for it; a line the
// scheduler wrote itself has none.
func (s *scheduler) addLine(e *entry, n uint32, line LogLine, credit int64, replayTable bool, now time.Time) {
	line.N = n
	var desc *SourceEntry
	if _, tabled := s.tabled[n]; !tabled {
		s.tabled[n] = struct{}{}
		desc = &SourceEntry{N: n, Ref: e.ref, Label: e.src.Label, Labels: e.src.Labels, Replay: replayTable}
	}
	for _, batch := range s.batch.add(line, credit, desc, now) {
		s.pushBatch(batch)
	}
}

// numberFor returns the n of a source's current instance, giving it one the first time.
func (s *scheduler) numberFor(e *entry) uint32 {
	if e.n != 0 && e.nInstance == e.src.Instance {
		return e.n
	}
	s.nextN++
	e.n, e.nInstance = s.nextN, e.src.Instance
	return e.n
}

// ---------------------------------------------------------------------------------------
// timers

// armTimer arms the one timer for the earliest deadline the session has, and returns its channel.
func (s *scheduler) armTimer() <-chan time.Time {
	at, ok := s.nextDeadline()
	if !ok {
		s.timerCh, s.timerAt = nil, time.Time{}
		return nil
	}
	if s.timerCh == nil || !s.timerAt.Equal(at) {
		s.timerCh = s.clock.After(at.Sub(s.clock.Now()))
		s.timerAt = at
	}
	return s.timerCh
}

func (s *scheduler) nextDeadline() (time.Time, bool) {
	var at time.Time
	have := false
	consider := func(t time.Time) {
		if !have || t.Before(at) {
			at, have = t, true
		}
	}
	if t, ok := s.batch.deadline(); ok {
		consider(t)
	}
	if s.summaryDirty && s.nextSummary.After(s.clock.Now()) {
		consider(s.nextSummary)
	}
	if t, ok := s.slotDeadline(); ok {
		consider(t)
	}
	return at, have
}

// onTimer does what has come due.
func (s *scheduler) onTimer() {
	s.timerCh, s.timerAt = nil, time.Time{}
	now := s.clock.Now()
	if t, ok := s.batch.deadline(); ok && !t.After(now) {
		s.sealBatch()
	}
	s.onSlotTimer(now)
}

// ---------------------------------------------------------------------------------------
// view and snapshot

func (s *scheduler) currentView() *catalogView {
	if s.view != nil && !s.viewDirty {
		return s.view
	}
	rows := make([]row, 0, len(s.catalog))
	for _, e := range s.catalog {
		rows = append(rows, row{info: s.infoOf(e), text: e.text, rank: e.src.Rank})
	}
	s.view = newCatalogView(rows, s.revision, s.dims)
	s.viewDirty = false
	return s.view
}

// snapshot describes the session as it is now. The sources of the catalog are part of it only
// when withSources is set: building them means building the view of the catalog.
func (s *scheduler) snapshot(withSources bool) *Session {
	snap := &Session{
		ID:            s.id,
		Origins:       []OriginInfo{{ResourceKey: s.origin.ResourceKey, ResourceID: s.origin.ResourceID}},
		Options:       s.options,
		Status:        s.status,
		EndCause:      s.endCause,
		EndMessage:    s.endMsg,
		Summary:       s.summary(),
		ReplayMarkers: s.replayAccepts,
		CreatedAt:     s.createdAt,
	}
	if withSources {
		snap.Sources = s.currentView().snapshot(s.limit)
	}
	return snap
}

// ---------------------------------------------------------------------------------------
// end

// finish ends the session: it stops the readers, publishes the last picture, tells the
// consumer how the session ended and waits, for a while, for it to take what is queued. The
// session is done, and the connection it ran on is released, only when the readers have
// returned; the consumer does not wait for them.
func (s *scheduler) finish() {
	if s.ctx.Err() == nil {
		// The session ran out of work: end what it holds.
		s.cancel(errSessionCompleted)
	}
	cause := context.Cause(s.ctx)
	if s.endCause == 0 {
		s.endCause, s.endMsg = endCauseOf(cause)
	}
	s.stopReaders()
	s.endSources()
	s.status = SessionEnded
	s.final.Store(&finalState{session: s.snapshot(true), view: s.currentView()})
	close(s.stopped)
	s.drainOnEnd()
	s.wg.Wait()
	close(s.done)
}

// endSources marks the sources that held a slot as ended: their streams are being closed.
func (s *scheduler) endSources() {
	for e := range s.holders {
		s.setState(e, StateEnded)
	}
}

// endCauseOf says why a session ended, from the cause of its context.
func endCauseOf(cause error) (EndCause, string) {
	switch {
	case errors.Is(cause, errSessionCompleted):
		return EndCompleted, "Every source has finished."
	case errors.Is(cause, errSessionClosed), errors.Is(cause, errStreamClosed):
		return EndClosed, "Log session closed."
	case errors.Is(cause, errPluginStopped):
		return EndPluginStopped, "The plugin is stopping."
	}
	return EndConnectionLost, "The connection of the session ended."
}

// drainOnEnd queues the last summary, when the counts changed since the one that went last, and
// the end of the session, and gives the consumer a while to take what is queued. The last
// summary is not held by the throttle: it is the last picture of the session. Lines that have not
// gone are dropped when the session ends.
func (s *scheduler) drainOnEnd() {
	ended := Event{Type: EventSessionEnded, Cause: s.endCause, Message: s.endMsg}
	if s.summaryDirty {
		s.summaryDirty = false
		s.pushSummary()
	}
	s.sealBatch()
	s.push(frame{out: StreamOutput{SessionID: s.id, Event: &ended}})
	var grace <-chan time.Time
	for s.outHead < len(s.outq) {
		if grace == nil {
			grace = s.clock.After(endGrace)
		}
		out, head := s.outHeadChan()
		select {
		case out <- head:
			s.popFrame()
		case <-grace:
			// The consumer did not take what is queued in time. The lines and the events are
			// dropped; the end is not, because it is the only message that says how the session
			// ended. A session that ended with its stream has no consumer left to tell.
			if !errors.Is(context.Cause(s.ctx), errStreamClosed) {
				s.m.deliverLate(StreamOutput{SessionID: s.id, Event: &ended})
			}
			return
		}
	}
}
