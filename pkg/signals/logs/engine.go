package logs

import (
	"container/heap"
	"errors"
	"io"
	"slices"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// errPanicked is what a reader returns when the plugin's code panicked: the source fails for good, with a class that
// says nothing of the panic.
var errPanicked = errors.New("logs: a source panicked")

// classifyFailure names the class of a failure of a source's stream, with the kinds of the SDK's typed errors, and says
// whether it is permanent: failed at once, no retry. Every other class, and every error that is not typed (a transport
// error), is transient.
func classifyFailure(err error) (string, bool) {
	if errors.Is(err, errPanicked) {
		return string(signals.FailInternal), true
	}
	kind := signals.ProviderErrorKindOf(err)
	switch kind {
	case signals.FailUnsupported, signals.FailNotFound, signals.FailInvalid, signals.FailDenied:
		return string(kind), true
	case signals.FailUnavailable, signals.FailDeadline, signals.FailTooLarge, signals.FailCanceled, signals.FailInternal:
	}
	return string(kind), false
}

// endedReason reports whether err is, or wraps, an EndedError, as a value or as a pointer, and gives its reason as the
// plugin wrote it.
func endedReason(err error) (string, bool) {
	var value EndedError
	if errors.As(err, &value) {
		return value.Reason, true
	}
	var pointer *EndedError
	if errors.As(err, &pointer) && pointer != nil {
		return pointer.Reason, true
	}
	return "", false
}

// errTypedFailure stands for a typed failure of a source where its control errors are looked for.
var errTypedFailure = errors.New("logs: a typed failure")

// controlCause is what is read of an error of a source to find a control error in it: ErrResumeCut,
// ErrSourceNotReady, ErrReplayUnknown, an EndedError or the end of the stream. A typed failure of the SDK is judged by
// its kind before anything that it wraps: its cause is the provider's own, and ends, resumes or holds no source.
func controlCause(err error) error {
	var typed *signals.ProviderError
	if errors.As(err, &typed) {
		return errTypedFailure
	}
	return err
}

// isCleanEnd reports whether a reader's result is the end of its stream.
func isCleanEnd(err error) bool { return err == nil || errors.Is(controlCause(err), io.EOF) }

// unsafeText reports whether a character is one that text for a report is never shown with.
func unsafeText(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029'
}

// cleanReason makes the text that a plugin gives for the end of a source fit a report: at most MaxReasonBytes, cut
// where a character ends, and every byte that is not UTF-8, every control character and every format character a
// U+FFFD.
func cleanReason(reason string) string {
	out := make([]rune, 0, min(len(reason), MaxReasonBytes))
	size := 0
	for i := 0; i < len(reason); {
		r, n := utf8.DecodeRuneInString(reason[i:])
		if (r == utf8.RuneError && n == 1) || unsafeText(r) {
			r = utf8.RuneError
		}
		if size += utf8.RuneLen(r); size > MaxReasonBytes {
			break
		}
		out = append(out, r)
		i += n
	}
	return string(out)
}

type engineConfig struct {
	Now      func() time.Time
	Jitter   func(time.Duration) time.Duration
	Follow   bool
	Previous bool
	Limit    int
	Ceiling  int
	// TailBudget is the session's budget of lines to start the sources with, or zero.
	TailBudget int64
	// SinceTime is the time that the session reads from, or nil.
	SinceTime *time.Time
	// Classify says the class of a failure of a stream and whether it is permanent.
	Classify func(error) (class string, permanent bool)
	// Resume is where the sources of an earlier session stopped, as ValidateResume accepted it.
	Resume []ResumePoint
}

// engine is the scheduling of a session: which sources hold slots, when each opens, when each tries again, and what the
// breaker holds back. It is a state machine and owns no goroutine, no timer and no clock: it is told what happened
// and the time, and it says what to do (take) and when it next has to be told (deadline). The runner of a session
// (Scheduler) does what it says; a test drives it by hand.
//
// What it holds is bounded: at most MaxSources sources, a point of resume for each at most, and the queues of the
// waiting and of the starts, which hold sources and never more than there are.
type engine struct {
	cfg        engineConfig
	nodes      map[SourceRef]*node
	ids        map[string]SourceRef
	waiting    waitHeap
	pins       int // pinned sources in the queue of the waiting
	holders    int
	holdSet    map[*node]struct{}
	stoppingN  int
	startQ     []*node
	deadlines  deadlineHeap
	bucket     startBucket
	br         breaker
	counts     map[signals.SourceState]int
	nSelected  int
	acts       []action
	nextGen    uint64
	sealed     bool
	resumeByID map[string]ResumePoint
	failSeq    uint64
	// startSet is the sources that held a slot when the start of the session was marked, which the readiness of the
	// session waits for.
	startSet map[*node]struct{}
	started  bool
}

func newEngine(cfg engineConfig) *engine {
	if cfg.Classify == nil {
		cfg.Classify = classifyFailure
	}
	if cfg.Jitter == nil {
		cfg.Jitter = func(d time.Duration) time.Duration { return d }
	}
	cfg.Limit = max(min(cfg.Limit, cfg.Ceiling), 1)
	e := &engine{
		cfg: cfg, nodes: map[SourceRef]*node{}, ids: map[string]SourceRef{}, holdSet: map[*node]struct{}{},
		counts: make(map[signals.SourceState]int, stateKinds), resumeByID: make(map[string]ResumePoint, len(cfg.Resume)),
	}
	for _, p := range cfg.Resume {
		e.resumeByID[p.ID] = p
	}
	return e
}

func (e *engine) now() time.Time { return e.cfg.Now() }

// add makes a source known. It is not selected until want says so. A source that is not valid, or is one more than the
// session may hold, is refused and holds nothing.
func (e *engine) add(src Source) error {
	if !validSourceID(src.ID) || len(src.Rank) > MaxSourceRankValues || src.Intro.Source != src.Ref {
		return ErrBadSource
	}
	if ValidateIntroduction(&src.Intro) != nil {
		return ErrBadSource
	}
	if _, twice := e.nodes[src.Ref]; twice {
		return ErrDuplicateSource
	}
	if _, twice := e.ids[src.ID]; twice {
		return ErrDuplicateSource
	}
	if len(e.nodes) >= MaxSources {
		return ErrTooManySources
	}
	src.Rank = slices.Clone(src.Rank)
	n := &node{src: src, state: signals.StateAvailable, heapIdx: -1, dlIdx: -1, pending: src.Pending}
	if p, ok := e.resumeByID[src.ID]; ok {
		n.lastTS, n.skipAt, n.delivered = p.After, p.SkipAt, p.SkipAt
		delete(e.resumeByID, src.ID)
	}
	e.nodes[src.Ref] = n
	e.ids[src.ID] = src.Ref
	e.counts[n.state]++
	return nil
}

// remove forgets a source and stops what it holds. A source whose reader has not returned is forgotten when it does.
func (e *engine) remove(ref SourceRef) {
	n := e.nodes[ref]
	if n == nil || n.removed {
		return
	}
	n.removed = true
	e.release(n)
	n.failClass = ""
	if n.selected {
		n.selected = false
		e.nSelected--
	}
	delete(e.ids, n.src.ID)
	if n.gen == 0 {
		e.forget(n)
	}
	e.reconcile()
}

func (e *engine) forget(n *node) {
	e.counts[n.state]--
	delete(e.nodes, n.src.Ref)
}

// want says of each source whether the selection covers it and whether it includes it. Slots are given when all of them
// are set: the share of the tail budget that a source opens with is that of the whole selection.
func (e *engine) want(wants ...SourceWant) {
	for _, w := range wants {
		n := e.nodes[w.Ref]
		if n == nil || n.removed {
			continue
		}
		e.setPinned(n, w.Pinned)
		e.setSelected(n, w.Selected)
	}
	e.reconcile()
}

func (e *engine) setPinned(n *node, pinned bool) {
	if n.pinned == pinned {
		return
	}
	if n.heapIdx >= 0 {
		if pinned {
			e.pins++
		} else {
			e.pins--
		}
	}
	n.pinned = pinned
	if n.heapIdx >= 0 {
		heap.Fix(&e.waiting, n.heapIdx)
	}
	e.touch(n)
	if pinned && n.state == signals.StateFailed {
		// A pin on a failed source asks for another try.
		n.failClass = ""
		e.setState(n, signals.StateAvailable)
		e.place(n)
	}
}

func (e *engine) setSelected(n *node, selected bool) {
	if n.selected == selected {
		return
	}
	n.selected = selected
	if selected {
		e.nSelected++
	} else {
		e.nSelected--
	}
	e.touch(n)
	if selected {
		e.place(n)
		return
	}
	e.release(n)
	n.failClass = ""
	e.setState(n, signals.StateAvailable)
}

// place gives a source that holds no slot the state its selection calls for: not selected is available, and selected
// waits for a slot. A failed source stays failed and an ended one stays ended until it is told to start again.
func (e *engine) place(n *node) {
	switch {
	case n.removed:
	case !n.selected:
		e.release(n)
		n.failClass = ""
		e.setState(n, signals.StateAvailable)
	case n.pending && !n.slot:
		e.leaveQueues(n)
		e.setState(n, signals.StatePending)
	case n.slot && !n.stopping, n.state == signals.StateFailed, n.state == signals.StateEnded:
	default:
		e.setWaiting(n)
	}
}

func (e *engine) setWaiting(n *node) {
	e.setState(n, signals.StateWaiting)
	if n.heapIdx < 0 {
		heap.Push(&e.waiting, n)
		if n.pinned {
			e.pins++
		}
	}
}

// leaveQueues takes a source out of the queue of the waiting and of the starts.
func (e *engine) leaveQueues(n *node) {
	if n.heapIdx >= 0 {
		if n.pinned {
			e.pins--
		}
		heap.Remove(&e.waiting, n.heapIdx)
	}
	if n.queued {
		n.queued = false
		e.startQ = slices.DeleteFunc(e.startQ, func(o *node) bool { return o == n })
	}
}

// release stops whatever a source that is no longer selected, or has left the catalog, holds.
func (e *engine) release(n *node) {
	e.leaveQueues(n)
	e.stopSlot(n)
}

func (e *engine) setState(n *node, st signals.SourceState) {
	if n.state == st {
		return
	}
	e.counts[n.state]--
	if n.state == signals.StateEnded {
		n.endedMsg = ""
	}
	n.state = st
	e.counts[st]++
	e.touch(n)
}

// touch notes that a source changed: its report is due, when it is selected or was when it was last reported.
func (e *engine) touch(n *node) {
	if n.removed || !n.selected && !n.reported {
		return
	}
	n.reported = n.selected
	e.acts = append(e.acts, action{kind: actState, ref: n.src.Ref})
}

func (e *engine) active() int { return e.holders - e.stoppingN }

// reconcile brings the slots in line with the selection, the pins and the limit:
//
//   - lowering the limit stops unpinned sources, lowest first, then pins, until the sources that stream fit the limit
//     (rule 4);
//   - a pin takes a free slot, and when none is free stops the lowest-ordered unpinned source, never a pin (rule 2);
//     under an open breaker it stops none, because nothing would start in its place;
//   - free slots go to the waiting sources in order: pin, rank, id (rule 3).
//
// A source that streams keeps streaming: nothing here compares ranks of sources that hold slots (rule 1).
func (e *engine) reconcile() {
	for e.active() > e.cfg.Limit {
		victim := e.victim(true)
		if victim == nil {
			break
		}
		e.preempt(victim)
	}
	for e.pins > 0 && !e.breakerOpen() && e.cfg.Limit-e.active() < e.pins {
		victim := e.victim(false)
		if victim == nil {
			break
		}
		e.preempt(victim)
	}
	e.promote()
	e.drainStarts(e.now())
	e.settleProbe()
}

// victim picks the source to stop: the lowest-ordered one that is not pinned or, when pins may be stopped too and
// nothing else is left, the lowest-ordered pin.
func (e *engine) victim(allowPins bool) *node {
	var pick *node
	for n := range e.holdSet {
		if n.stopping || (n.pinned && !allowPins) {
			continue
		}
		switch {
		case pick == nil,
			pick.pinned && !n.pinned,
			pick.pinned == n.pinned && pick.before(n):
			pick = n
		}
	}
	return pick
}

// preempt takes a slot from a source, which waits for another.
func (e *engine) preempt(n *node) {
	e.leaveQueues(n)
	e.stopSlot(n)
	e.setWaiting(n)
}

// promote gives free slots to the waiting sources in order, while the breaker is closed.
func (e *engine) promote() {
	for !e.breakerOpen() {
		if e.promoteNext() == nil {
			return
		}
	}
}

// promoteNext gives a free slot, if there is one, to the waiting source that streams first. A waiting source whose
// reader has not returned yet waits for it, and the next one is taken.
func (e *engine) promoteNext() *node {
	if e.holders >= e.cfg.Limit {
		return nil
	}
	var aside []*node
	var promoted *node
	for promoted == nil && e.waiting.Len() > 0 {
		n := e.waiting.pop()
		if n.pinned {
			e.pins--
		}
		if n.gen != 0 {
			aside = append(aside, n)
			continue
		}
		e.assignSlot(n)
		promoted = n
	}
	for _, n := range aside {
		heap.Push(&e.waiting, n)
		if n.pinned {
			e.pins++
		}
	}
	return promoted
}

// assignSlot gives a slot to a waiting source; its stream opens as soon as a start is allowed.
func (e *engine) assignSlot(n *node) {
	n.slot = true
	e.holders++
	e.holdSet[n] = struct{}{}
	e.requeue(n)
}

// requeue has a source that keeps its slot open its stream again, as far as the start rate allows.
func (e *engine) requeue(n *node) {
	e.setState(n, signals.StateConnecting)
	n.queued = true
	e.startQ = append(e.startQ, n)
}

// freeSlot takes a slot back from a source whose reader has returned.
func (e *engine) freeSlot(n *node) {
	if !n.slot {
		return
	}
	n.slot = false
	e.dropDeadline(n)
	e.holders--
	delete(e.holdSet, n)
}

// stopSlot makes a source give up its slot: its reader is told to stop and the slot is free when the reader has
// returned; a source without a reader gives it up at once.
func (e *engine) stopSlot(n *node) {
	if !n.slot {
		return
	}
	if n.gen == 0 {
		e.freeSlot(n)
		return
	}
	if !n.stopping {
		n.stopping = true
		e.stoppingN++
		e.acts = append(e.acts, action{kind: actStop, ref: n.src.Ref, gen: n.gen})
	}
}

// drainStarts opens the sources that were given a slot, the one that streams first before the others, as far as the
// start rate allows.
func (e *engine) drainStarts(now time.Time) {
	for len(e.startQ) > 0 {
		if !e.bucket.allow(now) {
			return
		}
		best := 0
		for i, n := range e.startQ {
			if n.before(e.startQ[best]) {
				best = i
			}
		}
		n := e.startQ[best]
		e.startQ = slices.Delete(e.startQ, best, best+1)
		n.queued = false
		e.startReader(n)
	}
}

// modeFor says what the next opening of a source is for.
func (e *engine) modeFor(n *node) openMode {
	switch {
	case n.tailNext:
		return openTail
	case n.delivered > 0 && n.lastTS != 0:
		return openResume
	}
	return openFirst
}

// tailShare is a source's share of the session's tail budget: the budget divided among the sources that stream, and at
// least MinTailLines. Zero when the session has no budget.
func (e *engine) tailShare() int64 {
	if e.cfg.TailBudget <= 0 {
		return 0
	}
	share := int64(max(1, min(e.cfg.Limit, e.nSelected)))
	return max(MinTailLines, e.cfg.TailBudget/share)
}

func (e *engine) startReader(n *node) {
	mode := e.modeFor(n)
	e.nextGen++
	n.gen = e.nextGen
	req := StreamRequest{Ref: n.src.Ref, ID: n.src.ID, Follow: e.cfg.Follow, Previous: e.cfg.Previous}
	if e.cfg.SinceTime != nil {
		since := *e.cfg.SinceTime
		req.SinceTime = &since
	}
	switch mode {
	case openResume:
		after := time.UnixMicro(n.lastTS)
		req.TailLines = ResumeMaxLines
		req.SinceTime = &after
		req.Resume = &Resume{After: after, SkipAt: n.skipAt}
	case openFirst, openTail:
		req.TailLines = e.tailShare()
	}
	e.acts = append(e.acts, action{kind: actStart, ref: n.src.Ref, gen: n.gen, mode: mode, req: req})
}

// opened tells the engine that the stream of a reader is open.
func (e *engine) opened(ref SourceRef, gen uint64, caughtUp bool) {
	n := e.nodes[ref]
	if n == nil || n.gen != gen || n.stopping {
		return
	}
	mode := e.modeFor(n)
	n.everOpened = true
	n.openedAt = e.now()
	e.resetBreaker()
	e.setState(n, signals.StateStreaming)
	switch {
	case n.tailNext:
		n.tailNext = false
		e.acts = append(e.acts, action{
			kind: actLine, ref: ref, level: severity.Warning, text: "some lines may be missing", owed: true, atEnd: true,
		})
	case mode == openResume:
		e.acts = append(e.acts, action{kind: actLine, ref: ref, level: severity.Info, text: "resumed", owed: true})
	}
	if caughtUp {
		e.acts = append(e.acts, action{kind: actCaughtUp, ref: ref})
	}
	e.reconcile()
}

// delivered tells the engine of a line that a reader delivered, which moves the point of the source. A line with no
// time and a line from before the point move nothing but the count.
func (e *engine) delivered(ref SourceRef, gen uint64, ts int64) {
	n := e.nodes[ref]
	if n == nil || n.gen != gen {
		return
	}
	n.delivered++
	switch {
	case ts > n.lastTS:
		n.lastTS, n.skipAt = ts, 1
	case ts != 0 && ts == n.lastTS:
		// The count is held at a bound that a resume cannot pass: past it the resume cuts, and the source opens with its
		// tail.
		n.skipAt = min(n.skipAt+1, ResumeMaxLines+1)
	}
}

// live reports whether the reader of the generation is the one that the source has and is not being stopped.
func (e *engine) live(ref SourceRef, gen uint64) bool {
	n := e.nodes[ref]
	return n != nil && n.gen == gen && !n.stopping
}

// done tells the engine that a reader has returned, and why.
func (e *engine) done(ref SourceRef, gen uint64, err error) {
	n := e.nodes[ref]
	if n == nil || n.gen != gen {
		return
	}
	n.gen = 0
	opened := n.openedAt
	n.openedAt = time.Time{}
	if n.stopping {
		n.stopping = false
		e.stoppingN--
		e.freeSlot(n)
		if n.removed {
			e.forget(n)
		}
		e.reconcile()
		return
	}
	control := controlCause(err)
	reason, ended := endedReason(control)
	switch {
	case errors.Is(control, ErrResumeCut):
		// The stream did not reach where the source stopped: it opens with its tail.
		n.tailNext = true
		e.requeue(n)
	case errors.Is(control, ErrSourceNotReady):
		// The source cannot be opened yet: it takes no slot, and nothing is counted against it.
		e.freeSlot(n)
		n.pending = true
		e.setState(n, signals.StatePending)
	case ended:
		e.endSource(n, reason)
	case isCleanEnd(err):
		e.freeSlot(n)
		e.setState(n, signals.StateEnded)
	default:
		class, permanent := e.cfg.Classify(err)
		if permanent {
			e.failSource(n, class)
		} else {
			e.reconnect(n, class, opened)
		}
	}
	e.reconcile()
}

// endSource ends a source that said, with an EndedError, that it has no stream to give and will have none. It is not a
// failure: no failure is counted and the breaker is left as it was.
func (e *engine) endSource(n *node, reason string) {
	reason = cleanReason(reason)
	e.freeSlot(n)
	n.endedMsg = reason
	e.setState(n, signals.StateEnded)
	text := "ended"
	if reason != "" {
		text += ": " + reason
	}
	e.acts = append(e.acts, action{kind: actLine, ref: n.src.Ref, level: severity.Info, text: text})
}

// failureWords says a class of failure to a person who reads the log.
func failureWords(class string) string {
	switch signals.ProviderErrorKind(class) {
	case signals.FailDenied:
		return "access was denied"
	case signals.FailNotFound:
		return "it was not found"
	case signals.FailUnsupported:
		return "it is not supported"
	case signals.FailInvalid:
		return "the request is not valid"
	case signals.FailUnavailable:
		return "it cannot be reached"
	case signals.FailDeadline:
		return "it took too long to answer"
	case signals.FailTooLarge:
		return "its answer is too large"
	case signals.FailCanceled:
		return "it was canceled"
	case signals.FailInternal:
	}
	return "internal error"
}

// failSource ends a source for good: it keeps no slot and is not tried again, unless it is pinned anew. A permanent
// failure counts in the run that holds the breaker.
func (e *engine) failSource(n *node, class string) {
	e.markFailed(n, class)
	if class == e.br.class {
		e.br.run++
	} else {
		e.br.class, e.br.run = class, 1
	}
}

// markFailed puts a source in the failed state with its class, and writes the line that says so. The line is the words
// of the class, which are this package's: nothing of the error that the source returned.
func (e *engine) markFailed(n *node, class string) {
	e.freeSlot(n)
	n.failClass = class
	e.failSeq++
	n.failSeq = e.failSeq
	n.attempts = 0
	e.setState(n, signals.StateFailed)
	text := "failed: " + failureWords(class)
	e.acts = append(e.acts, action{kind: actLine, ref: n.src.Ref, level: severity.Error, text: text})
}

// reconnect keeps a source's slot and opens its stream again after a backoff. A session that does not follow gives it
// MaxAttemptsWithoutFollow attempts, and then fails it, so that the session can complete; that failure is not a run of
// permanent ones, and does not hold the breaker.
func (e *engine) reconnect(n *node, class string, openedAt time.Time) {
	now := e.now()
	if !openedAt.IsZero() && now.Sub(openedAt) >= StableAfter {
		n.attempts = 0
	}
	n.attempts++
	if !e.cfg.Follow && n.attempts >= MaxAttemptsWithoutFollow {
		e.markFailed(n, class)
		return
	}
	e.br.transient = class
	e.dropDeadline(n)
	n.retryAt = now.Add(backoff(n.attempts, e.cfg.Jitter))
	heap.Push(&e.deadlines, n)
	e.setState(n, signals.StateReconnecting)
}

func (e *engine) dropDeadline(n *node) {
	if n.dlIdx >= 0 {
		heap.Remove(&e.deadlines, n.dlIdx)
	}
	n.retryAt = time.Time{}
}

// breakerOpen reports whether repeated failures hold promotions back.
func (e *engine) breakerOpen() bool {
	return e.br.run >= BreakerThreshold || e.allReconnecting()
}

// allReconnecting reports whether every source that holds a slot is reconnecting.
func (e *engine) allReconnecting() bool {
	return e.counts[signals.StateReconnecting] > 0 && e.counts[signals.StateConnecting] == 0 &&
		e.counts[signals.StateStreaming] == 0
}

// resetBreaker gives the breaker a fresh start: no run of failures, no probe.
func (e *engine) resetBreaker() { e.br = breaker{} }

// probeBusy reports whether the source that was let through still holds its slot: it has neither opened, which would
// have closed the breaker, nor failed.
func (e *engine) probeBusy() bool { return e.br.probe != nil && e.br.probe.slot }

// settleProbe arms the probe of an open breaker while a waiting source could take a free slot, and disarms it when
// none could.
func (e *engine) settleProbe() {
	if e.br.run < BreakerThreshold || e.waiting.Len() == 0 || e.holders >= e.cfg.Limit || e.probeBusy() {
		e.br.probeAt = time.Time{}
		return
	}
	if e.br.probeAt.IsZero() {
		e.br.probeAt = e.now().Add(backoff(e.br.run-BreakerThreshold+1, e.cfg.Jitter))
	}
}

// letOneThrough gives a free slot to the waiting source that streams first, past the breaker.
func (e *engine) letOneThrough() {
	if e.br.run < BreakerThreshold {
		return
	}
	if n := e.promoteNext(); n != nil {
		e.br.probe = n
	}
}

// setLimit changes how many sources stream at once, up to the ceiling. A limit below one changes nothing.
func (e *engine) setLimit(n int) {
	if n < 1 {
		return
	}
	if l := min(n, e.cfg.Ceiling); l != e.cfg.Limit {
		e.cfg.Limit = l
		e.resetBreaker()
		e.reconcile()
	}
}

// seal says that no source is to be added any more, so that a session that does not follow can complete.
func (e *engine) seal() {
	e.sealed = true
}

// tick does what has come due at now: the opening pace, the backoff of a source, and the probe of the breaker.
func (e *engine) tick(now time.Time) {
	if !e.br.probeAt.IsZero() && !e.br.probeAt.After(now) {
		e.br.probeAt = time.Time{}
		e.letOneThrough()
	}
	var due []*node
	for e.deadlines.Len() > 0 && !e.deadlines.nodes[0].retryAt.After(now) {
		due = append(due, e.deadlines.pop())
	}
	slices.SortFunc(due, func(a, b *node) int {
		switch {
		case a.before(b):
			return -1
		case b.before(a):
			return 1
		}
		return 0
	})
	for _, n := range due {
		n.retryAt = time.Time{}
		if n.state == signals.StateReconnecting && n.slot {
			e.requeue(n)
		}
	}
	e.drainStarts(now)
	e.settleProbe()
}

// deadline is the earliest time that the engine has to be told the time for, if there is one: the next start that the
// pace allows, the next source that is due to reconnect, or the probe of an open breaker.
func (e *engine) deadline() (time.Time, bool) {
	var at time.Time
	have := false
	consider := func(t time.Time) {
		if !have || t.Before(at) {
			at, have = t, true
		}
	}
	if len(e.startQ) > 0 {
		consider(e.bucket.nextAt())
	}
	if !e.br.probeAt.IsZero() {
		consider(e.br.probeAt)
	}
	if e.deadlines.Len() > 0 {
		consider(e.deadlines.nodes[0].retryAt)
	}
	return at, have
}

// take returns what the engine asks to be done, and forgets it.
func (e *engine) take() []action {
	acts := e.acts
	e.acts = nil
	return acts
}

// complete reports whether a session that does not follow has run out of work: no source holds a slot or is about to,
// and none waits for one, so every selected source has ended or failed. Sources that wait behind an open breaker count
// as work that will not be done: a session that does not follow has no one to wait for the probes of a breaker.
func (e *engine) complete() bool {
	if e.cfg.Follow || !e.sealed || e.holders > 0 || len(e.startQ) > 0 {
		return false
	}
	return e.waiting.Len() == 0 || e.br.run >= BreakerThreshold
}

// nodeInfo is what the engine says of a source for the report of its state.
type nodeInfo struct {
	state     signals.SourceState
	why       signals.WaitingReason
	failClass string
	endedMsg  string
	selected  bool
	pinned    bool
}

// info describes a source that the engine holds.
func (e *engine) info(ref SourceRef) (nodeInfo, bool) {
	n := e.nodes[ref]
	if n == nil || n.removed {
		return nodeInfo{}, false
	}
	info := nodeInfo{
		state: n.state, failClass: n.failClass, endedMsg: n.endedMsg, selected: n.selected, pinned: n.pinned,
	}
	if n.state == signals.StateWaiting {
		info.why = signals.WaitingLimit
		if e.breakerOpen() {
			info.why = signals.WaitingBreaker
		}
	}
	return info, true
}

// reopen tries a source again that its kind said was not ready: it waits for a slot as a selected source does.
func (e *engine) reopen(ref SourceRef) {
	n := e.nodes[ref]
	if n == nil || n.removed || !n.pending || n.state != signals.StatePending {
		return
	}
	n.pending = false
	e.place(n)
	e.reconcile()
}

// setRank changes the rank of a source. A source that streams keeps streaming, and the order of the waiting changes.
func (e *engine) setRank(ref SourceRef, rank []int64) {
	n := e.nodes[ref]
	if n == nil || n.removed {
		return
	}
	n.src.Rank = slices.Clone(rank)
	if n.heapIdx >= 0 {
		heap.Fix(&e.waiting, n.heapIdx)
	}
	e.touch(n)
}

// failureClass is the class of the failure that holds promotions back, or of the latest failed source, or empty.
func (e *engine) failureClass() string {
	if e.br.run >= BreakerThreshold {
		return e.br.class
	}
	if e.allReconnecting() && e.br.transient != "" {
		return e.br.transient
	}
	var latest *node
	for _, n := range e.nodes {
		if n.state == signals.StateFailed && !n.removed && (latest == nil || n.failSeq > latest.failSeq) {
			latest = n
		}
	}
	if latest != nil {
		return latest.failClass
	}
	return ""
}

// markStart notes the sources that hold a slot now as the start of the session.
func (e *engine) markStart() {
	e.started = true
	e.startSet = make(map[*node]struct{}, e.holders)
	for n := range e.holdSet {
		e.startSet[n] = struct{}{}
	}
}

// readyNow reports whether the start has been marked and every source that was in it has opened, ended, failed or
// turned pending.
func (e *engine) readyNow() bool {
	if !e.started {
		return false
	}
	for n := range e.startSet {
		if !n.removed && !n.everOpened && (n.state == signals.StateConnecting || n.state == signals.StateReconnecting) {
			return false
		}
	}
	return true
}

// state returns the state of a source and, for a waiting one, why.
func (e *engine) state(ref SourceRef) (signals.SourceState, signals.WaitingReason, bool) {
	info, ok := e.info(ref)
	return info.state, info.why, ok
}
