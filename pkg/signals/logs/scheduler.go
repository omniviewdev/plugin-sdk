package logs

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

const (
	// jitterDivisor makes the default jitter a fifth of the delay either way.
	jitterDivisor = 5
	// controlBuffer and readerBuffer are the room of the channels of calls and of what the readers send, which are
	// logs v2's.
	controlBuffer = 16
	readerBuffer  = 256
)

// ErrSchedulerEnded is what a call of a scheduler returns once it has ended.
var ErrSchedulerEnded = errors.New("logs: the scheduler has ended")

// ErrBadConfig is a configuration of a scheduler that is not valid.
var ErrBadConfig = errors.New("logs: the configuration of a scheduler is not valid")

// errNoStream is what a source's Open gave when it returned neither a stream nor an error.
var errNoStream = errors.New("logs: a source returned no stream")

// Config is what a scheduler is made with.
type Config struct {
	// Sink is the session's sink, which takes the frames and the reports: the seam to the transport (PR 6 implements
	// it). The scheduler sends on one goroutine, and Send waits for the credit of the host, so a host that sends none
	// holds the frames that are queued and, through the flow of the session, stops the readers.
	Sink signals.Sink
	// Source is what the frames say of where their data came from.
	Source signals.Source
	// Clock is the time. Nil is the real clock.
	Clock Clock
	// Jitter spreads a backoff. It gets the delay and returns one that the scheduler holds to
	// [ReconnectInitialDelay, ReconnectMaxDelay]. Nil is a spread of a fifth either way, from a random source.
	Jitter func(time.Duration) time.Duration
	// Follow and Previous are those of the session's open request.
	Follow, Previous bool
	// Limit is how many sources stream at once, and Ceiling the most that it may be. Zero is DefaultSourceLimit and
	// SourceLimitCeiling. Neither is more than signals.MaxSourceLimitCeiling.
	Limit, Ceiling int
	// TailBudget is the lines that the first openings of the sources share, or zero for none.
	TailBudget int64
	// SinceTime is the time that the session reads from, or nil.
	SinceTime *time.Time
	// Resume is where the sources of an earlier session stopped, as the host gave it back. New checks it with
	// ValidateResume.
	Resume []ResumePoint
}

// Scheduler runs the sources of one session: it gives them slots, opens and reads their streams, reconnects, and puts
// their lines in frames for the session's sink. It owns one goroutine for its decisions (the one that calls Run), one
// for the sender, and one for each reader that runs, and Run returns only when every one of them has.
//
// The deadlines that it arms are one-shot, one at a time, for the earliest of: the batch that is open
// (signals.BatchDelay from its first line), the next start that the opening pace allows, the next source that is due
// to reconnect, and the probe of an open breaker. It arms none while it has none of these, which an idle session
// does not.
type Scheduler struct {
	cfg   Config
	clock Clock
	eng   *engine
	flow  *flow

	ctl     chan msgCall
	in      chan any
	stopped chan struct{}
	wg      sync.WaitGroup // the readers
	// running is how many readers run, which a test reads.
	running atomic.Int32
	ctx     context.Context
	cancel  context.CancelCauseFunc

	// What the goroutine of Run owns.
	srcs    map[SourceRef]*sourceState
	readers map[SourceRef]*opening
	batch   Batcher
	dirty   map[SourceRef]struct{}
	timerCh <-chan time.Time
	timerAt time.Time

	// The output: what the goroutine of Run queues and the sender sends. num is the sender's.
	outMu   sync.Mutex
	out     []outItem
	outWake chan struct{}
	closing bool
	num     Numbering
}

type sourceState struct {
	src        Source
	introduced bool
	owed       []action
	last       nodeInfo
	lastOK     bool
}

// opening is one opening of a source: the goroutine that opens its stream and reads it.
type opening struct {
	ref      SourceRef
	gen      uint64
	cancel   context.CancelFunc
	req      StreamRequest
	mode     openMode
	src      Source
	replay   *replayCount
	caughtUp bool
}

type outItem struct {
	batch *Batch
	event *signals.SessionEvent
}

type (
	msgCall   struct{ fn func() }
	msgOpened struct {
		ref      SourceRef
		gen      uint64
		caughtUp bool
	}
	msgChunk struct {
		ref   SourceRef
		gen   uint64
		chunk *Chunk
	}
	msgDone struct {
		ref SourceRef
		gen uint64
		err error
	}
)

// defaultJitter spreads a delay by a fifth either way.
func defaultJitter(d time.Duration) time.Duration {
	fifth := int64(d) / jitterDivisor
	if fifth <= 0 {
		return d
	}
	return d - time.Duration(fifth) + time.Duration(rand.Int64N(fifth+fifth+1)) //nolint:gosec // The spread of a delay.
}

// New makes a scheduler, or refuses a configuration that is not valid.
func New(cfg Config) (*Scheduler, error) {
	if cfg.Sink == nil || cfg.Limit < 0 || cfg.Ceiling < 0 || cfg.TailBudget < 0 ||
		cfg.Limit > signals.MaxSourceLimitCeiling || cfg.Ceiling > signals.MaxSourceLimitCeiling {
		return nil, ErrBadConfig
	}
	if cfg.SinceTime != nil && (cfg.SinceTime.UnixMicro() < 0 || cfg.SinceTime.UnixMicro() > signals.MaxSafeInt) {
		return nil, ErrBadConfig
	}
	if err := ValidateResume(cfg.Resume); err != nil {
		return nil, err
	}
	if cfg.Limit == 0 {
		cfg.Limit = signals.DefaultSourceLimit
	}
	if cfg.Ceiling == 0 {
		cfg.Ceiling = max(signals.SourceLimitCeiling, cfg.Limit)
	}
	if cfg.Clock == nil {
		cfg.Clock = RealClock{}
	}
	if cfg.Jitter == nil {
		cfg.Jitter = defaultJitter
	}
	s := &Scheduler{
		cfg: cfg, clock: cfg.Clock, flow: newFlow(signals.FlowBudgetBytes, SourceBufferBytes),
		ctl: make(chan msgCall, controlBuffer), in: make(chan any, readerBuffer), stopped: make(chan struct{}),
		srcs: map[SourceRef]*sourceState{}, readers: map[SourceRef]*opening{}, dirty: map[SourceRef]struct{}{},
		outWake: make(chan struct{}, 1),
	}
	s.batch.Source = cfg.Source
	s.eng = newEngine(engineConfig{
		Now: cfg.Clock.Now, Jitter: cfg.Jitter, Follow: cfg.Follow, Previous: cfg.Previous, Limit: cfg.Limit,
		Ceiling: cfg.Ceiling, TailBudget: cfg.TailBudget, SinceTime: cfg.SinceTime, Resume: cfg.Resume,
	})
	return s, nil
}

// Run serves the scheduler until ctx ends, or, for a session that does not follow and has been told that no source is
// to come (Finish), until every source has finished. It returns after every goroutine that it started has returned, and
// with the cause of the end: nil for a session that completed. A source's Open that does not honour its context is not
// waited for by anything but this: a plugin that blocks there blocks the return of Run.
func (s *Scheduler) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancelCause(ctx)
	s.ctx, s.cancel = ctx, cancel
	var sending sync.WaitGroup
	sending.Add(1)
	go func() {
		defer sending.Done()
		s.sendLoop()
	}()
	completed := s.loop()
	if completed {
		// The session ran out of work: what is queued goes first, and then the end.
		s.closeOutput()
		sending.Wait()
		cancel(nil)
	} else {
		cancel(context.Cause(ctx))
	}
	close(s.stopped)
	sending.Wait()
	s.wg.Wait()
	if completed {
		return nil
	}
	return context.Cause(ctx)
}

// loop is the goroutine of the scheduler's decisions. It reports whether the session ran out of work.
func (s *Scheduler) loop() bool {
	for {
		if s.afterChange() {
			return true
		}
		timerCh := s.armTimer()
		select {
		case <-s.ctx.Done():
			return false
		case m := <-s.ctl:
			m.fn()
		case m := <-s.in:
			s.handleIn(m)
		case <-timerCh:
			s.onTimer()
		}
	}
}

// call runs fn on the scheduler's goroutine and returns what it returned, or fails when the scheduler has ended.
func (s *Scheduler) call(ctx context.Context, fn func() error) error {
	var err error
	ran := make(chan struct{})
	m := msgCall{fn: func() { err = fn(); close(ran) }}
	select {
	case s.ctl <- m:
	case <-s.stopped:
		return ErrSchedulerEnded
	case <-ctx.Done():
		return context.Cause(ctx)
	}
	select {
	case <-ran:
		return err
	case <-s.stopped:
		select {
		case <-ran:
			return err
		default:
			return ErrSchedulerEnded
		}
	}
}

// Add makes a source known to the scheduler. It is not read until Want selects it. A source that is not valid, or that
// would be more than MaxSources, is refused and holds nothing. The scheduler keeps the source's Intro and Info as they
// are given: the caller does not change them.
func (s *Scheduler) Add(ctx context.Context, src Source) error {
	return s.call(ctx, func() error {
		info := src.Info
		info.ID, info.State = src.ID, signals.StateAvailable
		if info.Validate() != nil {
			return ErrBadSource
		}
		if err := s.eng.add(src); err != nil {
			return err
		}
		s.srcs[src.Ref] = &sourceState{src: src}
		s.apply(s.eng.take())
		return nil
	})
}

// Remove forgets a source and stops what it holds.
func (s *Scheduler) Remove(ctx context.Context, ref SourceRef) error {
	return s.call(ctx, func() error {
		s.eng.remove(ref)
		s.apply(s.eng.take())
		delete(s.srcs, ref)
		delete(s.dirty, ref)
		return nil
	})
}

// Want says whether the selection covers a source and whether it includes it.
func (s *Scheduler) Want(ctx context.Context, ref SourceRef, selected, pinned bool) error {
	return s.call(ctx, func() error {
		s.eng.want(ref, selected, pinned)
		s.apply(s.eng.take())
		return nil
	})
}

// SetLimit changes how many sources stream at once, up to the ceiling.
func (s *Scheduler) SetLimit(ctx context.Context, n int) error {
	return s.call(ctx, func() error {
		s.eng.setLimit(n)
		s.apply(s.eng.take())
		return nil
	})
}

// Finish says that no source is to be added any more, so that a session that does not follow completes when the sources
// that it holds have finished. A session that follows never completes.
func (s *Scheduler) Finish(ctx context.Context) error {
	return s.call(ctx, func() error {
		s.eng.seal()
		return nil
	})
}

// apply does what the engine asked.
func (s *Scheduler) apply(acts []action) {
	for _, a := range acts {
		switch a.kind {
		case actStart:
			s.startReader(a)
		case actStop:
			if r := s.readers[a.ref]; r != nil && r.gen == a.gen {
				r.cancel()
			}
		case actLine:
			s.applyLine(a)
		case actState:
			s.dirty[a.ref] = struct{}{}
		case actCaughtUp:
			s.applyCaughtUp(a.ref)
		}
	}
}

func (s *Scheduler) applyLine(a action) {
	st := s.srcs[a.ref]
	if st == nil {
		return
	}
	if a.owed {
		st.owed = append(st.owed, a)
		return
	}
	s.marker(a.ref, a.level, a.text, 0)
}

func (s *Scheduler) applyCaughtUp(ref SourceRef) {
	if r := s.readers[ref]; r != nil {
		r.caughtUp = true
	}
	if st := s.srcs[ref]; st != nil {
		s.report(signals.SessionEvent{Kind: signals.SessionCaughtUp, SourceID: st.src.ID})
	}
}

// afterChange reports the sources whose state changed, and the end of a session that has run out of work.
func (s *Scheduler) afterChange() bool {
	s.flushStates()
	if s.eng.complete() {
		s.sealBatch()
		s.push(outItem{event: &signals.SessionEvent{Kind: signals.SessionEnded, Cause: signals.EndCompleted}})
		return true
	}
	return false
}

// flushStates reports the sources whose state changed, as far as the output has room: while more than maxQueuedOutput
// items wait for it, the sources stay on the list, which MaxSources bounds, and their reports go when the queue has
// gone down.
func (s *Scheduler) flushStates() {
	for ref := range s.dirty {
		if s.outLen() >= maxQueuedOutput {
			return
		}
		delete(s.dirty, ref)
		st := s.srcs[ref]
		info, ok := s.eng.info(ref)
		if st == nil || !ok {
			continue
		}
		if st.lastOK && st.last == info {
			continue
		}
		reported := st.lastOK && st.last.selected
		st.last, st.lastOK = info, true
		if !info.selected && !reported {
			continue
		}
		s.report(signals.SessionEvent{Kind: signals.SessionSource, Source: sourceInfo(st, info)})
	}
}

// sourceInfo describes a source as the session reports it. What it says of a failure is the sentence of its class,
// which is this package's, and never a word of the error.
func sourceInfo(st *sourceState, info nodeInfo) signals.SourceInfo {
	out := st.src.Info
	out.ID = st.src.ID
	out.State, out.WaitingReason = info.state, info.why
	out.Selected, out.Pinned = info.selected, info.pinned
	out.EndedMessage = info.endedMsg
	if info.failClass != "" {
		out.FailureCode = info.failClass
		out.FailureMessage = signals.ProviderErrorKind(info.failClass).Sentence()
	}
	return out
}

// report queues an event after the lines that came before it.
func (s *Scheduler) report(ev signals.SessionEvent) {
	s.sealBatch()
	s.push(outItem{event: &ev})
}

func (s *Scheduler) sealBatch() {
	if b, ok := s.batch.Take(); ok {
		s.push(outItem{batch: &b})
	}
}

// addLine puts a line in the batch, with the entry of its source when it is the first line that names it.
func (s *Scheduler) addLine(line Line, credit int64) {
	var intro *Introduction
	if st := s.srcs[line.Source]; st != nil && !st.introduced {
		st.introduced = true
		intro = &st.src.Intro
	}
	for _, b := range s.batch.Add(line, credit, intro, s.clock.Now()) {
		s.push(outItem{batch: &b})
	}
}

// marker writes a lifecycle line of a source, with the time ts, or the time that it is written when ts is zero.
func (s *Scheduler) marker(ref SourceRef, level severity.Severity, text string, ts int64) {
	if ts == 0 {
		ts = s.clock.Now().UnixMicro()
	}
	s.addLine(Lifecycle(ref, level, text, ts, false), 0)
}

// writeOwed writes the lines that an opening owes, ahead of the first line that it delivers, with that line's time, or,
// when it ends before it delivers one, only the lines that are not to go unsaid.
func (s *Scheduler) writeOwed(ref SourceRef, ts int64, withLine bool) {
	st := s.srcs[ref]
	if st == nil {
		return
	}
	owed := st.owed
	st.owed = nil
	for _, a := range owed {
		if withLine || a.atEnd {
			s.marker(ref, a.level, a.text, ts)
		}
	}
}

// ---------------------------------------------------------------------------------------
// readers

func (s *Scheduler) startReader(a action) {
	st := s.srcs[a.ref]
	if st == nil {
		return
	}
	ctx, cancel := context.WithCancel(s.ctx)
	r := &opening{ref: a.ref, gen: a.gen, cancel: cancel, req: a.req, mode: a.mode, src: st.src}
	s.readers[a.ref] = r
	s.running.Add(1)
	s.wg.Add(1)
	go s.runReader(ctx, r)
}

// post hands the scheduler a message; it gives up when the session ends.
func (s *Scheduler) post(m any) bool {
	select {
	case s.in <- m:
		return true
	case <-s.ctx.Done():
		return false
	}
}

func (s *Scheduler) runReader(ctx context.Context, r *opening) {
	defer s.wg.Done()
	defer s.running.Add(-1)
	defer r.cancel()
	err := s.guardedRead(ctx, r)
	s.post(msgDone{ref: r.ref, gen: r.gen, err: err})
}

// guardedRead reads a source, and turns a panic of the plugin's code into errPanicked: the panic does not reach the
// host or end the plugin, and nothing of it is kept, since what it says is the plugin's.
func (s *Scheduler) guardedRead(ctx context.Context, r *opening) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = errPanicked
		}
	}()
	return s.readSource(ctx, r)
}

// readSource opens the source's stream and reads it to its end. A nil error is the end of the stream.
func (s *Scheduler) readSource(ctx context.Context, r *opening) error {
	if r.src.Open == nil {
		return signals.Unsupported(nil)
	}
	if err := s.countReplay(ctx, r); err != nil {
		return err
	}
	replay := r.replay
	rc, err := r.src.Open(ctx, r.req)
	if err != nil {
		return err
	}
	if rc == nil {
		return errNoStream
	}
	if !s.post(msgOpened{ref: r.ref, gen: r.gen, caughtUp: replay.empty()}) {
		closeSafely(rc)
		return context.Cause(ctx)
	}
	var opts Options
	if r.mode == openResume && r.req.Resume != nil {
		k := &skipper{after: r.req.Resume.After.UnixMicro(), skipAt: r.req.Resume.SkipAt}
		opts.Filter = k.filter
	}
	if replay != nil {
		opts.Replay = replay.take
	}
	return ReadSource(ctx, rc, opts, func(ctx context.Context, c *Chunk) error {
		credit := c.Credit()
		if acquireErr := s.flow.acquire(ctx, r.ref, credit); acquireErr != nil {
			return acquireErr
		}
		if !s.post(msgChunk{ref: r.ref, gen: r.gen, chunk: c}) {
			s.flow.release(r.ref, credit)
			return context.Cause(ctx)
		}
		return nil
	})
}

// countReplay asks the source how many of the first lines of the stream that it is about to open are replay. A resumed
// opening has no replay, and a stream that does not follow is all replay: neither is counted. A count that cannot be
// given fails the attempt as a failed open does; ErrReplayUnknown only leaves the opening without markers. What it
// counts is set on the opening.
func (s *Scheduler) countReplay(ctx context.Context, r *opening) error {
	if r.src.ReplayCount == nil || r.mode == openResume {
		return nil
	}
	if !s.cfg.Follow {
		r.replay = &replayCount{finite: true}
		return nil
	}
	n, err := r.src.ReplayCount(ctx, r.req)
	switch {
	case errors.Is(err, ErrReplayUnknown):
		return nil
	case err != nil:
		return err
	case n < 0:
		return signals.Invalid(nil)
	}
	r.replay = &replayCount{remaining: n}
	return nil
}

// handleIn handles what a reader sent.
func (s *Scheduler) handleIn(m any) {
	switch m := m.(type) {
	case msgOpened:
		if r := s.readers[m.ref]; r != nil && r.gen == m.gen {
			s.eng.opened(m.ref, m.gen, m.caughtUp)
			s.apply(s.eng.take())
		}
	case msgChunk:
		s.onChunk(m)
	case msgDone:
		s.onDone(m)
	}
}

// onChunk puts the lines that a reader read in the batch, and moves the source's resume point. The credit of a chunk
// goes back when its lines have been sent, or at once when the chunk is of a reader that was stopped.
func (s *Scheduler) onChunk(m msgChunk) {
	c := m.chunk
	if !s.eng.live(m.ref, m.gen) {
		s.flow.release(m.ref, c.Credit())
		return
	}
	var rows int64
	for i := range c.Len() {
		rows += LineCredit(c.Row(i).Len)
	}
	slack := c.Credit() - rows
	origin := signals.OriginCurrent
	if s.cfg.Previous {
		origin = signals.OriginPrevious
	}
	for i := range c.Len() {
		row := c.Row(i)
		s.writeOwed(m.ref, row.Time, true)
		if row.Gap {
			s.marker(m.ref, severity.Warning, "some lines may be missing", row.Time)
		}
		credit := LineCredit(row.Len)
		if i == 0 {
			credit += slack
		}
		s.addLine(c.Line(i, m.ref, origin), credit)
		if row.Last {
			s.apply([]action{{kind: actCaughtUp, ref: m.ref}})
		}
		s.eng.delivered(m.ref, m.gen, row.Time)
	}
}

// onDone handles a reader that has returned.
func (s *Scheduler) onDone(m msgDone) {
	r := s.readers[m.ref]
	if r == nil || r.gen != m.gen {
		return
	}
	delete(s.readers, m.ref)
	s.writeOwed(m.ref, 0, false)
	if r.replay != nil && !r.caughtUp {
		// The stream ended, or was stopped, before its replay was counted out: this opening has no more to replay.
		s.apply([]action{{kind: actCaughtUp, ref: m.ref}})
	}
	s.eng.done(m.ref, m.gen, m.err)
	s.apply(s.eng.take())
}

// ---------------------------------------------------------------------------------------
// the one deadline

func (s *Scheduler) nextDeadline() (time.Time, bool) {
	at, have := s.batch.Deadline()
	if t, ok := s.eng.deadline(); ok && (!have || t.Before(at)) {
		at, have = t, true
	}
	return at, have
}

// armTimer arms the one deadline for the earliest thing that is due, and returns its channel. It arms none when nothing
// is due, and it does not arm again for a deadline that it has armed.
func (s *Scheduler) armTimer() <-chan time.Time {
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

// onTimer does what has come due.
func (s *Scheduler) onTimer() {
	s.timerCh, s.timerAt = nil, time.Time{}
	now := s.clock.Now()
	if t, ok := s.batch.Deadline(); ok && !t.After(now) {
		s.sealBatch()
	}
	s.eng.tick(now)
	s.apply(s.eng.take())
}

// ---------------------------------------------------------------------------------------
// the output

func (s *Scheduler) push(it outItem) {
	s.outMu.Lock()
	s.out = append(s.out, it)
	s.outMu.Unlock()
	select {
	case s.outWake <- struct{}{}:
	default:
	}
}

func (s *Scheduler) outLen() int {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	return len(s.out)
}

// closeOutput tells the sender that nothing more is queued, so that it returns when it has sent what is.
func (s *Scheduler) closeOutput() {
	s.outMu.Lock()
	s.closing = true
	s.outMu.Unlock()
	select {
	case s.outWake <- struct{}{}:
	default:
	}
}

// nextOut waits for the next item of the output, or for the end of the session.
func (s *Scheduler) nextOut() (outItem, bool) {
	for {
		s.outMu.Lock()
		if len(s.out) > 0 {
			it := s.out[0]
			s.out[0] = outItem{}
			s.out = s.out[1:]
			if len(s.out) == 0 {
				s.out = nil
			}
			s.outMu.Unlock()
			return it, true
		}
		closing := s.closing
		s.outMu.Unlock()
		if closing {
			return outItem{}, false
		}
		select {
		case <-s.outWake:
		case <-s.ctx.Done():
			return outItem{}, false
		}
	}
}

// sendLoop is the one goroutine that sends: it makes the frame of each batch with the numbers that the sink gives,
// sends it, which waits for the host's credit, and gives the flow credit of its lines back to the sources that held it.
func (s *Scheduler) sendLoop() {
	for {
		it, ok := s.nextOut()
		if !ok {
			return
		}
		if it.event != nil {
			if err := s.cfg.Sink.Report(s.ctx, *it.event); err != nil {
				s.cancel(err)
				return
			}
			continue
		}
		frame, err := it.batch.Frame(s.cfg.Sink.Next(), &s.num)
		if err != nil {
			s.cancel(err)
			return
		}
		err = s.cfg.Sink.Send(s.ctx, frame)
		for _, c := range it.batch.Credits {
			s.flow.release(c.Source, c.Credit)
		}
		if err != nil {
			s.cancel(err)
			return
		}
	}
}
