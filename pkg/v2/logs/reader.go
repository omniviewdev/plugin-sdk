package logsv2

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"runtime/debug"
	"time"
	"unicode/utf8"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

const (
	// maxChunkLines and maxChunkBytes bound what a reader hands the scheduler at once.
	maxChunkLines = MaxBatchLines
	maxChunkBytes = 256 << 10
)

// reader is the goroutine that opens and reads one source for one slot. It never touches the
// catalog: it tells the scheduler what it did in messages, and the scheduler decides.
type reader struct {
	e        *entry // identity only
	gen      uint64
	n        uint32 // names the instance it reads in the lines it sends
	instance string
	ctx      context.Context
	cancel   context.CancelFunc
	kind     SourceKind
	req      OpenRequest
	// openedAt is when the stream opened, on the scheduler's clock; zero until it did.
	openedAt time.Time
	mode     openMode
	// reason is the plugin's text for the restart this opening is, when it gave one.
	reason string
	// skip drops the lines of a resumed stream that were delivered before.
	skip *skipper
	// cut is set by the goroutine when a resume could not reach its point.
	cut bool
	// replay counts the replay of the opening, when the plugin said how much there is;
	// replayTable says so in the source's table entry. The goroutine sets both before it
	// reports the stream open; afterwards only the scheduler reads them.
	replay      *replayCount
	replayTable bool
	// caughtUp is set by the scheduler when it reported the end of the replay.
	caughtUp bool
	// owed is what the opening has yet to write ahead of the first line it delivers; the scheduler
	// sets it when the stream opens.
	owed []owedLine
}

// owedLine is a lifecycle line that an opening writes ahead of the first line it delivers, with that
// line's timestamp. The lines of an opening are older than the moment the SDK noticed it, and a
// line stamped with the time it is written would sit after them in a view that places lines by
// their timestamp.
type owedLine struct {
	level LogLevel
	text  string
	// atEnd is set for a line that an opening which ends before it delivers a line writes when it
	// ends, with the time of the write: a restart and a gap are not to go unsaid. The resumed line
	// is not set: an opening that delivers no line writes none.
	atEnd bool
}

// openMode says what an opening of a source is for.
type openMode int

const (
	// openFirst is the first opening of a source: the last lines it holds.
	openFirst openMode = iota
	// openResume opens again where the stream stopped.
	openResume
	// openRestart opens a new instance of the source from its start, and opens it from its start again
	// while it has delivered no line.
	openRestart
	// openTail opens a source that cannot be resumed with its tail: a gap is possible.
	openTail
)

// errResumeCut is what a reader returns when the stream of a resume did not reach the point
// where the source stopped within the bounds of a resume.
var errResumeCut = errors.New("resume cut")

// errPanicked is what a reader returns when the plugin's code panicked: the source fails for
// good, with a message that says nothing of the panic.
var errPanicked = resourceError("INTERNAL", "The log source failed unexpectedly.")

// skipper drops the lines of a resumed stream that came before the resume point: the lines
// before After, and the first SkipAt lines at After, the ones that were delivered already.
// It gives up when that takes more than ResumeMaxLines lines or ResumeMaxBytes bytes, or when
// a line has no timestamp to compare.
type skipper struct {
	after   int64
	skipAt  int
	skipped int
	lines   int
	bytes   int
	done    bool
}

// filter decides what to do with the next line of the stream: keep it, drop it, or cut the resume.
// A line that is kept after fewer lines at the resume point than were delivered there means the
// stream started after the point, because a tail of the plugin's source cut it: the lines in
// between are lost, and the line is kept with gap set.
func (k *skipper) filter(ts int64, size int) (keep, gap, cut bool) {
	if k.done {
		return true, false, false
	}
	if ts == 0 {
		return false, false, true
	}
	if ts > k.after || ts == k.after && k.skipped >= k.skipAt {
		k.done = true
		return true, k.skipped < k.skipAt, false
	}
	if k.lines >= ResumeMaxLines || k.bytes+size > ResumeMaxBytes {
		return false, false, true
	}
	k.lines++
	k.bytes += size
	if ts == k.after {
		k.skipped++
	}
	return false, false, false
}

// rawLine is a line a reader read.
type rawLine struct {
	ts      int64
	content []byte
	replay  bool // one of the lines the source already held when the stream opened
	last    bool // the last of them
	gap     bool // the first line of a resume that the stream started after its point
}

// msgOpened tells the scheduler that a reader's stream is open. caughtUp is set when the
// source had no replay to deliver.
type msgOpened struct {
	r        *reader
	caughtUp bool
}

// msgChunk hands the scheduler lines in the order they were read.
type msgChunk struct {
	r      *reader
	lines  []rawLine
	credit int64
}

// msgDone tells the scheduler that a reader has returned, and why.
type msgDone struct {
	r   *reader
	err error
}

// modeFor says what the next opening of a source is for.
func (s *scheduler) modeFor(e *entry) openMode {
	switch {
	case e.tailNext:
		return openTail
	case !e.everOpened:
		return openFirst
	case e.openedInstance != e.src.Instance:
		return openRestart
	case e.delivered == 0 && e.fromStart:
		// A new instance has no resume point until it has delivered a line of its own: it opens from
		// its start again.
		return openRestart
	case e.delivered == 0:
		// Nothing was delivered: there is nothing to go on from.
		return openFirst
	case e.lastTS != 0:
		return openResume
	}
	return openTail
}

// tailShare is the source's share of the session's tail budget: the budget divided among
// the sources that stream, and at least MinTailLines. Zero when the session has no budget.
func (s *scheduler) tailShare() int64 {
	if s.options.TailBudget <= 0 {
		return 0
	}
	share := int64(max(1, min(s.limit, s.nSelected)))
	return max(MinTailLines, s.options.TailBudget/share)
}

// openRequest describes the stream to open for a source.
func (s *scheduler) openRequest(e *entry, mode openMode) OpenRequest {
	req := OpenRequest{
		Ref: e.ref, Origin: s.origin, Source: e.src, Follow: s.options.Follow, Previous: s.options.Previous,
	}
	if s.options.SinceTime != nil {
		since := *s.options.SinceTime
		req.SinceTime = &since
	}
	switch mode {
	case openResume:
		after := time.UnixMicro(e.lastTS)
		req.TailLines = ResumeMaxLines
		req.SinceTime = &after
		req.Resume = &Resume{After: after, SkipAt: e.skipAt}
	case openRestart:
	case openFirst, openTail:
		req.TailLines = s.tailShare()
	}
	return req
}

// startReader starts the goroutine that opens and reads a source that holds a slot.
func (s *scheduler) startReader(e *entry) {
	mode := s.modeFor(e)
	s.nextGen++
	ctx, cancel := context.WithCancel(s.ctx)
	r := &reader{
		e: e, gen: s.nextGen, n: s.numberFor(e), instance: e.src.Instance, ctx: ctx, cancel: cancel,
		kind: s.kinds[e.src.Kind], req: s.openRequest(e, mode), mode: mode, reason: e.restartReason,
	}
	if mode == openResume {
		r.skip = &skipper{after: e.lastTS, skipAt: e.skipAt}
	}
	e.run = r
	s.wg.Add(1)
	go s.runReader(r)
}

// post hands the scheduler a message; it gives up when the session ends.
func (s *scheduler) post(m any) bool {
	select {
	case s.in <- m:
		return true
	case <-s.ctx.Done():
		return false
	}
}

func (s *scheduler) runReader(r *reader) {
	defer s.wg.Done()
	defer r.cancel()
	s.post(msgDone{r: r, err: s.guardedRead(r)})
}

// guardedRead reads a source, and turns a panic of the plugin's code into errPanicked: the
// panic and its stack are logged, and never reach the host or end the plugin.
func (s *scheduler) guardedRead(r *reader) (err error) {
	defer func() {
		if p := recover(); p != nil {
			s.log.Errorw(s.ctx, "a log source panicked", "source_id", r.e.ref.ID, "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
			err = errPanicked
		}
	}()
	return s.readSource(r)
}

// closeStream closes a source's stream. A panic in the plugin's Close is logged and no more:
// the stream is closed as far as the SDK can tell.
func (s *scheduler) closeStream(r *reader, rc io.Closer) {
	defer func() {
		if p := recover(); p != nil {
			s.log.Errorw(s.ctx, "the close of a log stream panicked", "source_id", r.e.ref.ID, "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
		}
	}()
	_ = rc.Close()
}

// readSource opens the source's stream and reads it to its end. A nil error is the end of the stream.
func (s *scheduler) readSource(r *reader) error {
	if r.kind.Open == nil {
		return resourceError("UNSUPPORTED", "Unknown source kind.")
	}
	pctx := *s.pctx
	pctx.Context = r.ctx
	if err := s.countReplay(r, &pctx); err != nil {
		return err
	}
	rc, err := r.kind.Open(&pctx, r.req)
	if err != nil {
		return err
	}
	if rc == nil {
		return resourceError("INTERNAL", "A source returned no stream.")
	}
	if !s.post(msgOpened{r: r, caughtUp: r.replay.empty()}) {
		s.closeStream(r, rc)
		return r.ctx.Err()
	}
	// Closing the stream interrupts a blocked read when the reader is stopped.
	closed := make(chan struct{})
	stop := context.AfterFunc(r.ctx, func() {
		defer close(closed)
		s.closeStream(r, rc)
	})
	defer func() {
		if !stop() {
			<-closed
		} else {
			s.closeStream(r, rc)
		}
	}()
	return s.consume(r, rc)
}

// countReplay asks the source's kind how many of the first lines of the stream it is about to
// open are replay, for a session whose plugin accepted replay markers. A resumed opening has no
// replay, and a stream that does not follow is all replay: neither is counted. A count that
// cannot be given fails the attempt as a failed open does; ErrReplayUnknown only leaves the
// opening without markers.
func (s *scheduler) countReplay(r *reader, pctx *types.PluginContext) error {
	if !s.replayAccepts || r.kind.ReplayCount == nil || r.mode == openResume {
		return nil
	}
	if !r.req.Follow {
		r.replay, r.replayTable = &replayCount{finite: true}, true
		return nil
	}
	n, err := r.kind.ReplayCount(pctx, r.req)
	switch {
	case errors.Is(err, ErrReplayUnknown):
		return nil
	case err != nil:
		return err
	case n < 0:
		return resourceError("PROVIDER_ERROR", "A replay count must not be negative.")
	}
	r.replay, r.replayTable = &replayCount{remaining: n}, true
	return nil
}

// consume reads lines and hands them to the scheduler in chunks. The credit of a chunk is
// acquired before it is handed over, so a consumer that stops reading stops the reader.
func (s *scheduler) consume(r *reader, rc io.Reader) error {
	var (
		lines  []rawLine
		size   int
		credit int64
	)
	flush := func() bool {
		if len(lines) == 0 {
			return true
		}
		if err := s.flow.acquire(r.ctx, credit); err != nil {
			return false
		}
		chunk := msgChunk{r: r, lines: lines, credit: credit}
		lines, size, credit = nil, 0, 0
		if !s.post(chunk) {
			s.flow.release(chunk.credit)
			return false
		}
		return true
	}
	err := scanLines(rc, func() { flush() }, func(ts int64, content []byte) bool {
		if r.ctx.Err() != nil {
			return false
		}
		gap := false
		if r.skip != nil {
			var keep, cut bool
			keep, gap, cut = r.skip.filter(ts, len(content))
			if cut {
				r.cut = true
				return false
			}
			if !keep {
				return true
			}
		}
		replay, last := r.replay.take()
		lines = append(lines, rawLine{ts: ts, content: bytes.Clone(content), replay: replay, last: last, gap: gap})
		size += len(content)
		credit += lineCredit(len(content))
		if len(lines) >= maxChunkLines || size >= maxChunkBytes {
			return flush()
		}
		return true
	})
	if errors.Is(err, errScanStopped) {
		if r.cut {
			return errResumeCut
		}
		return r.ctx.Err()
	}
	if !flush() {
		return r.ctx.Err()
	}
	return err
}

// handleIn handles what a reader sent. A message of a reader that is no longer the source's
// current one is dropped; its lines hold credit that is given back.
func (s *scheduler) handleIn(m any) {
	switch m := m.(type) {
	case msgOpened:
		if m.r.e.run == m.r && !m.r.e.stopping {
			s.onOpened(m)
		}
	case msgChunk:
		if m.r.e.run != m.r || m.r.e.stopping {
			s.flow.release(m.credit)
			return
		}
		s.onChunk(m)
	case msgDone:
		s.onDone(m)
	}
}

func (s *scheduler) onOpened(m msgOpened) {
	r := m.r
	e := r.e
	newInstance := r.instance != e.openedInstance
	e.everOpened = true
	e.openedInstance = r.instance
	if newInstance {
		// The point of the instance that was open is of no use to the new one: it has none until it
		// has delivered a line of its own, and a restart reads it from its start again until then.
		e.lastTS, e.skipAt, e.delivered = 0, 0, 0
		e.fromStart = r.mode == openRestart
	}
	r.openedAt = s.clock.Now()
	// A source that opens ends the run of failures and the reconnection of everything else.
	s.resetBreaker()
	s.transient = ""
	s.setState(e, StateStreaming)
	s.oweOpeningLines(r, newInstance)
	if m.caughtUp {
		s.caughtUp(r)
	}
	s.reconcile()
}

// oweOpeningLines notes the lifecycle lines that an opening calls for ahead of the lines of its
// stream: resumed when the source goes on where it stopped, restarted, with the plugin's reason
// when it gave one, for a new instance, and a gap when the opening could not go on where the
// source stopped. They are written by writeOwed, ahead of the first line the opening delivers or
// when it ends, under the n and the replay flag of the reader: the first of them is the first line
// of the n of a new instance, and the entry of the n is made from it. The opening that begins an
// instance says that it restarted, once: a later opening of an instance that delivered no line is a
// restart too, and says nothing more.
func (s *scheduler) oweOpeningLines(r *reader, newInstance bool) {
	e := r.e
	switch r.mode {
	case openResume:
		r.owed = append(r.owed, owedLine{level: LogLevelInfo, text: "resumed"})
	case openRestart:
		if newInstance {
			text := "restarted"
			if r.reason != "" {
				text += ": " + r.reason
			}
			r.owed = append(r.owed, owedLine{level: LogLevelWarn, text: text, atEnd: true})
			if r.instance == e.src.Instance {
				e.restartReason = ""
			}
		}
	case openTail:
		r.owed = append(r.owed, owedLine{level: LogLevelWarn, text: "some lines may be missing", atEnd: true})
		e.tailNext = false
	case openFirst:
	}
}

// writeOwed writes the lines an opening owes, in the order they were noted, under its n and its
// replay flag. Ahead of the first line the opening delivers they carry that line's timestamp ts,
// and a gap that the stream itself puts ahead of the line comes after them (see onChunk): restarted,
// resumed, gap, then the line. When the opening ends before it delivers a line, withLine is false:
// only the lines that are not to go unsaid are written, with the time of the write.
func (s *scheduler) writeOwed(r *reader, ts int64, withLine bool) {
	for _, o := range r.owed {
		if withLine || o.atEnd {
			s.marker(r.e, r.n, r.replayTable, o.level, o.text, ts)
		}
	}
	r.owed = nil
}

// caughtUp reports that the replay of a source's opening has been delivered.
func (s *scheduler) caughtUp(r *reader) {
	r.caughtUp = true
	s.emit(Event{Type: EventSourceCaughtUp, Ref: r.e.ref})
}

// onChunk adds the lines a reader read to the batch, and moves the source's resume point.
func (s *scheduler) onChunk(m msgChunk) {
	e := m.r.e
	now := s.clock.Now()
	origin := LogLineOriginCurrent
	if s.options.Previous {
		origin = LogLineOriginPrevious
	}
	for _, l := range m.lines {
		if len(m.r.owed) > 0 {
			s.writeOwed(m.r, l.ts, true)
		}
		if l.gap {
			s.marker(e, m.r.n, m.r.replayTable, LogLevelWarn, "some lines may be missing", l.ts)
		}
		s.addLine(e, m.r.n, LogLine{
			TimestampMicros: l.ts, Content: l.content, Origin: origin, Replay: l.replay,
		}, lineCredit(len(l.content)), m.r.replayTable, now)
		if l.last {
			s.caughtUp(m.r)
		}
		e.delivered++
		switch {
		case l.ts > e.lastTS:
			e.lastTS, e.skipAt = l.ts, 1
		case l.ts != 0 && l.ts == e.lastTS:
			e.skipAt++
		}
	}
}

// onDone handles a reader that has returned.
func (s *scheduler) onDone(m msgDone) {
	e := m.r.e
	if e.run != m.r {
		return
	}
	e.run = nil
	s.writeOwed(m.r, 0, false)
	if m.r.replay != nil && !m.r.caughtUp {
		// The stream ended, or was stopped, before its replay was counted out: this opening has
		// no more to replay.
		s.caughtUp(m.r)
	}
	if e.stopping {
		e.stopping = false
		s.stoppingN--
		s.freeSlot(e)
		s.reconcile()
		return
	}
	reason, ended := endedReason(m.err)
	switch {
	case e.src.Instance != "" && e.src.Instance != m.r.instance:
		// The source has a new instance: it opens from its start, in the slot it holds.
		s.requeue(e)
	case e.src.Instance == "":
		// Rule 6: a source without an instance is pending and holds no slot, whatever its stream did.
		s.freeSlot(e)
		s.setState(e, StatePending)
	case errors.Is(m.err, errPanicked):
		// The plugin's code panicked: the source fails for good.
		s.failSource(e, "INTERNAL", m.err)
	case errors.Is(m.err, errResumeCut):
		// The stream did not reach where the source stopped: it opens with its tail.
		e.tailNext = true
		s.requeue(e)
	case errors.Is(m.err, ErrSourceNotReady):
		s.freeSlot(e)
		s.setState(e, StatePending)
	case ended:
		s.endSource(e, m.r, reason)
	case isCleanEnd(m.err):
		s.freeSlot(e)
		s.setState(e, StateEnded)
	default:
		code, permanent := classify(m.err)
		if permanent {
			s.failSource(e, code, m.err)
		} else {
			s.reconnect(e, code, m.err, m.r)
		}
	}
	s.reconcile()
}

// endSource ends a source whose kind said, with an EndedError, that it has no stream to give and will
// have none. It is not a failure: no failure is counted and the breaker is left as it was. The
// source is ended for its instance, so that a change of its description does not open it again and
// a new instance does.
func (s *scheduler) endSource(e *entry, r *reader, reason string) {
	reason = cleanReason(reason)
	s.freeSlot(e)
	e.openedInstance = r.instance
	e.endedMsg = reason
	s.setState(e, StateEnded)
	text := "ended"
	if reason != "" {
		text += ": " + reason
	}
	s.systemLine(e, LogLevelInfo, text)
}

// failSource ends a source for good: it keeps no slot and is not tried again, unless it is
// pinned anew. A permanent failure counts in the run that holds the breaker.
func (s *scheduler) failSource(e *entry, code string, err error) {
	s.markFailed(e, code, err)
	if code == s.permClass {
		s.permRun++
	} else {
		s.permClass, s.permRun = code, 1
	}
}

// markFailed puts a source in the failed state with its class and message, and writes the line
// that says so.
func (s *scheduler) markFailed(e *entry, code string, err error) {
	s.freeSlot(e)
	s.failSeq++
	e.failCode, e.failMsg, e.failSeq = code, publicMessage(code, err), s.failSeq
	s.failed[e] = struct{}{}
	e.attempts = 0
	s.setState(e, StateFailed)
	text := "failed: " + code
	if e.failMsg != "" {
		text += ": " + e.failMsg
	}
	s.systemLine(e, LogLevelError, text)
}

// reconnect keeps a source's slot and opens its stream again after a backoff. A session that does
// not follow gives it MaxAttemptsWithoutFollow attempts, and then fails it, so that the session
// can complete; that failure is not a run of permanent ones, and does not hold the breaker.
func (s *scheduler) reconnect(e *entry, code string, err error, r *reader) {
	now := s.clock.Now()
	if !r.openedAt.IsZero() && now.Sub(r.openedAt) >= StableAfter {
		e.attempts = 0
	}
	e.attempts++
	if !s.options.Follow && e.attempts >= MaxAttemptsWithoutFollow {
		s.markFailed(e, code, err)
		return
	}
	s.transient = code
	e.retryAt = now.Add(s.backoff(e.attempts))
	s.setState(e, StateReconnecting)
}

// backoff is the delay before the nth try: one second doubling to thirty, spread by the jitter.
func (s *scheduler) backoff(attempts int) time.Duration {
	d := min(ReconnectInitialDelay<<min(attempts-1, 5), ReconnectMaxDelay)
	return min(max(s.jitter(d), ReconnectInitialDelay), ReconnectMaxDelay)
}

// publicMessage is the text a failed source shows: the plugin's own when its error carries
// one, which is public by contract, and otherwise one of the class. It never carries the
// text of a native error.
func publicMessage(code string, err error) string {
	var op *resourcev2.ResourceOperationError
	if errors.As(err, &op) && op != nil && op.Message != "" && len(op.Message) <= 256 &&
		utf8.ValidString(op.Message) && resourcev2.IsErrorCode(op.Code) {
		return op.Message
	}
	switch code {
	case "FORBIDDEN", "PERMISSION_DENIED", "UNAUTHORIZED":
		return "Access to the logs of the source was denied."
	case "NOT_FOUND":
		return "The source was not found."
	case "UNSUPPORTED":
		return "Logs are not supported for this source."
	}
	return "The logs of the source could not be read."
}

// requeue has a source that keeps its slot open its stream again, as far as the start rate allows.
func (s *scheduler) requeue(e *entry) {
	s.setState(e, StateConnecting)
	e.queued = true
	s.startQueue = append(s.startQueue, e)
}

// reopenNow ends the backoff of a source that waits to reconnect and has it open as soon as the start
// rate allows. A new instance asks for it: what the backoff waited for, a container that is to be
// started, is there. The resume point of the old instance is of no use to the new one, which opens
// from its start as a restart does.
func (s *scheduler) reopenNow(e *entry) {
	e.retryAt = time.Time{}
	e.tailNext = false
	s.requeue(e)
}

// stopReaders tells every reader to stop.
func (s *scheduler) stopReaders() {
	for e := range s.holders {
		if e.run != nil {
			e.run.cancel()
		}
	}
}
