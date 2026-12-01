package logsv2

import (
	"bytes"
	"context"
	"errors"
	"io"
	"time"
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
	s.setState(e, StateStreaming)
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
	case errors.Is(m.err, ErrSourceNotReady):
		s.freeSlot(e)
		s.setState(e, StatePending)
	case e.src.Instance != "" && e.src.Instance != m.r.instance:
		// The source has a new instance: it opens from its start, in the slot it holds.
		s.restart(e)
	default:
		s.freeSlot(e)
		if e.src.Instance == "" {
			s.setState(e, StatePending)
		} else {
			s.setState(e, StateEnded)
		}
	}
	s.reconcile()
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
	s.startReader(e)
}

// stopReaders tells every reader to stop.
func (s *scheduler) stopReaders() {
	for e := range s.holders {
		if e.run != nil {
			e.run.cancel()
		}
	}
}
