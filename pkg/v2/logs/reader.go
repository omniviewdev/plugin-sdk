package logsv2

import (
	"bytes"
	"context"
	"errors"
	"io"
	"time"
	"unicode/utf8"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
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
}

// rawLine is a line a reader read.
type rawLine struct {
	ts      int64
	content []byte
}

// msgOpened tells the scheduler that a reader's stream is open.
type msgOpened struct{ r *reader }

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

// openRequest describes the stream to open for a source.
func (s *scheduler) openRequest(e *entry) OpenRequest {
	req := OpenRequest{Ref: e.ref, Origin: s.origin, Source: e.src, Follow: s.options.Follow}
	if e.everOpened && e.delivered > 0 && e.lastTS != 0 && e.openedInstance == e.src.Instance {
		req.Resume = &Resume{After: time.UnixMicro(e.lastTS), SkipAt: e.skipAt}
	}
	return req
}

// startReader starts the goroutine that opens and reads a source that holds a slot.
func (s *scheduler) startReader(e *entry) {
	s.nextGen++
	ctx, cancel := context.WithCancel(s.ctx)
	r := &reader{
		e: e, gen: s.nextGen, n: s.numberFor(e), instance: e.src.Instance, ctx: ctx, cancel: cancel,
		kind: s.kinds[e.src.Kind], req: s.openRequest(e),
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
	err := s.readSource(r)
	s.post(msgDone{r: r, err: err})
}

// readSource opens the source's stream and reads it to its end. A nil error is the end of the stream.
func (s *scheduler) readSource(r *reader) error {
	if r.kind.Open == nil {
		return resourceError("UNSUPPORTED", "Unknown source kind.")
	}
	pctx := *s.pctx
	pctx.Context = r.ctx
	rc, err := r.kind.Open(&pctx, r.req)
	if err != nil {
		return err
	}
	if rc == nil {
		return resourceError("INTERNAL", "A source returned no stream.")
	}
	if !s.post(msgOpened{r: r}) {
		_ = rc.Close()
		return r.ctx.Err()
	}
	// Closing the stream interrupts a blocked read when the reader is stopped.
	closed := make(chan struct{})
	stop := context.AfterFunc(r.ctx, func() {
		_ = rc.Close()
		close(closed)
	})
	err = s.consume(r, rc)
	if !stop() {
		<-closed
	} else {
		_ = rc.Close()
	}
	return err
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
		lines = append(lines, rawLine{ts: ts, content: bytes.Clone(content)})
		size += len(content)
		credit += lineCredit(len(content))
		if len(lines) >= maxChunkLines || size >= maxChunkBytes {
			return flush()
		}
		return true
	})
	if errors.Is(err, errScanStopped) {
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
			s.onOpened(m.r)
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

func (s *scheduler) onOpened(r *reader) {
	e := r.e
	e.everOpened = true
	e.openedInstance = r.instance
	r.openedAt = s.clock.Now()
	// A source that opens ends the run of failures and the reconnection of everything else.
	s.permClass, s.permRun, s.transient = "", 0, ""
	s.setState(e, StateStreaming)
	s.reconcile()
}

// onChunk adds the lines a reader read to the batch, and moves the source's resume point.
func (s *scheduler) onChunk(m msgChunk) {
	e := m.r.e
	now := s.clock.Now()
	for _, l := range m.lines {
		s.addLine(e, m.r.n, LogLine{
			TimestampMicros: l.ts, Content: l.content, Origin: LogLineOriginCurrent,
		}, false, now)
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
	if e.stopping {
		e.stopping = false
		s.stoppingN--
		s.freeSlot(e)
		s.reconcile()
		return
	}
	switch {
	case e.src.Instance != "" && e.src.Instance != m.r.instance:
		// The source has a new instance: it opens from its start, in the slot it holds.
		s.restart(e)
	case errors.Is(m.err, ErrSourceNotReady):
		s.freeSlot(e)
		s.setState(e, StatePending)
	case isCleanEnd(m.err):
		s.freeSlot(e)
		if e.src.Instance == "" {
			s.setState(e, StatePending)
		} else {
			s.setState(e, StateEnded)
		}
	default:
		code, permanent := classify(m.err)
		if permanent {
			s.failSource(e, code, m.err)
		} else {
			s.reconnect(e, code, m.r)
		}
	}
	s.reconcile()
}

// failSource ends a source for good: it keeps no slot and is not tried again, unless it is
// pinned anew.
func (s *scheduler) failSource(e *entry, code string, err error) {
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
	if code == s.permClass {
		s.permRun++
	} else {
		s.permClass, s.permRun = code, 1
	}
}

// reconnect keeps a source's slot and opens its stream again after a backoff.
func (s *scheduler) reconnect(e *entry, code string, r *reader) {
	now := s.clock.Now()
	if !r.openedAt.IsZero() && now.Sub(r.openedAt) >= StableAfter {
		e.attempts = 0
	}
	e.attempts++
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

// restart opens the new instance of a source after the reader of the old one has returned.
// A system line, with the plugin's reason when it gave one, comes before the new lines.
func (s *scheduler) restart(e *entry) {
	text := "restarted"
	if e.restartReason != "" {
		text += ": " + e.restartReason
	}
	e.restartReason = ""
	s.systemLine(e, LogLevelWarn, text)
	s.setState(e, StateConnecting)
	e.queued = true
	s.startQueue = append(s.startQueue, e)
}

// stopReaders tells every reader to stop.
func (s *scheduler) stopReaders() {
	for e := range s.holders {
		if e.run != nil {
			e.run.cancel()
		}
	}
}
