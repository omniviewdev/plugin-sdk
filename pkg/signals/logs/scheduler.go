package logs

import (
	"context"
	"errors"
	"math/rand/v2"
	"reflect"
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

// ErrSubjectConflict is a source that defines a subject that the session already holds with another definition.
var ErrSubjectConflict = errors.New("logs: a subject is defined twice, and not the same")

// ErrTablesFull is a source whose entries would take the tables of the session past the bytes that they may hold: the
// entries of the sources that were removed count until the sink has retired them.
var ErrTablesFull = errors.New("logs: the tables of the session cannot hold the entries of this source")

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
	// ValidateResume, and refuses (ErrResumeBeforeStart) a point that is earlier than SinceTime: it would let lines
	// through that the session did not ask for.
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
	// deferred is the sources that have lifecycle lines or a report of having caught up that wait for room in the
	// output, which MaxSources bounds; pendingMarks is how many lifecycle lines wait, in all the sources.
	deferred     map[SourceRef]struct{}
	pendingMarks int
	// The reports of the session: the catalog that the summary counts, the reports of the sources that left, and where
	// the summary and the readiness stand.
	cat           *CatalogInfo
	posted        map[string]signals.SessionEvent
	queuedSummary *signals.SessionEvent
	// succ are the sources that wait to replace another that is still streaming, by the ref of the one they replace,
	// and held the bytes of the tables that they hold back, so that nothing else takes the room that they need.
	succ         map[SourceRef]*successor
	held         int64
	summaryDirty bool
	nextSummary  time.Time
	begun        bool
	readySent    bool
	// removals are the sources that were removed and whose retirement waits for room in the output, in the order
	// that they were removed, and removing the handles of those, which a new source does not take. They are at most
	// MaxSources: a removal counts in retiring until the sink has taken it.
	removals []removal
	removing map[SourceRef]struct{}
	// reserved is the bytes that the entries of the sources that were added hold, or will hold, in the tables of the
	// session, from Add until the sink has retired them: the tables may hold at most MaxSessionTableBytes.
	reserved atomic.Int64
	// subjects is the definitions of the subjects that the sources that were added name, which Add registers: a
	// subject is introduced by whichever source of it reaches a frame first.
	subjects map[SubjectRef]*subjectEntry
	timerCh  <-chan time.Time
	timerAt  time.Time

	// The output: what the goroutine of Run queues and the sender sends. num is the sender's. gated says that the
	// goroutine of Run waits for the output to drain, and drained wakes it when it has. retiring is how many
	// retirements are queued, which count against the tables of the session until the sender has reported them.
	outMu   sync.Mutex
	out     []outItem
	outSize int
	outWake chan struct{}
	closing bool
	gated   atomic.Bool
	drained chan struct{}
	// starved says that a reader waits for credit, which a batch that is open may hold.
	starved  chan struct{}
	retiring atomic.Int64
	// stuck is how many readers were cancelled when the grace of their replacement ran out and have not returned.
	stuck atomic.Int64
	num   Numbering
}

type sourceState struct {
	src        Source
	introduced bool
	owed       []action
	last       nodeInfo
	lastOK     bool
	// marks are the lifecycle lines that wait for room in the output, in order, and lost how many were not kept.
	marks []mark
	lost  int
	// caughtUp says that the report of having caught up is held back. parked is the chunks of the source whose lines
	// wait behind it, or behind lines that do: they are held under the flow credit that they took.
	caughtUp bool
	parked   []parkedChunk
	// bytes is what the source's entry reserves in the tables.
	bytes int64
}

// parkedChunk is a chunk of which the rows from `from` have not been put in the batch.
type parkedChunk struct {
	m    msgChunk
	from int
}

// removal is a source that was removed, with the lifecycle lines that it had not written, which go before its
// retirement.
type removal struct {
	ref SourceRef
	st  *sourceState
}

// mark is a lifecycle line that waits for room in the output.
type mark struct {
	level severity.Severity
	text  string
	ts    int64
}

// subjectEntry is a subject that sources were added for: its definition, how many added sources name it, and how many
// of those have been introduced and not retired, which hold its entry in the session's table.
type subjectEntry struct {
	def   *NewSubject
	added int
	live  int
	bytes int64
}

// retireItem is the retirement of a source, and of its subject when it was the last that named it, which goes in the
// output after the lines of the source.
type retireItem struct {
	source         SourceRef
	subject        SubjectRef
	releaseSubject bool
	// srcBytes and subjectBytes are what the sink's retirement frees of the reservation: the entry of the source, and
	// that of the subject when no source is left that could name it.
	srcBytes, subjectBytes int64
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
	batch  *Batch
	event  *signals.SessionEvent
	retire *retireItem
}

// size is what the item weighs in the output: the bodies and a fixed cost for each line, or a report.
func (it outItem) size() int {
	if it.batch != nil {
		return it.batch.bodyBytes + len(it.batch.Lines)*outLineBytes
	}
	return outEventBytes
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
	if cfg.SinceTime != nil {
		since := cfg.SinceTime.UnixMicro()
		for _, p := range cfg.Resume {
			if p.After < since {
				return nil, ErrResumeBeforeStart
			}
		}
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
		deferred: map[SourceRef]struct{}{}, subjects: make(map[SubjectRef]*subjectEntry), removing: map[SourceRef]struct{}{},
		posted:  map[string]signals.SessionEvent{},
		succ:    map[SourceRef]*successor{},
		outWake: make(chan struct{}, 1), drained: make(chan struct{}, 1), starved: make(chan struct{}, 1),
	}
	s.flow.onWait = func() {
		select {
		case s.starved <- struct{}{}:
		default:
		}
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
	// No call is taken from here: one that comes later returns ErrSchedulerEnded at once, so that the sender, which
	// may be in a report that waits for such a call, is never waited for by one.
	close(s.stopped)
	if completed {
		// The session ran out of work: what is queued goes first, and then the end.
		s.closeOutput()
		sending.Wait()
	}
	// The cause is nil for a session that completed and sent everything, and is the failure of the sender, or of
	// the context, otherwise.
	err := context.Cause(ctx)
	cancel(err)
	sending.Wait()
	s.wg.Wait()
	return err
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
		case <-s.drained:
			// The sender took what was in its way: afterChange sends what was held back.
		case <-s.starved:
			// A reader waits for credit: afterChange sends the lines of the batch that is open, which hold some.
		case m := <-s.in:
			s.handleIn(m)
		case <-timerCh:
			s.onTimer()
		}
	}
}

// call runs fn on the scheduler's goroutine and returns what it returned. It fails when the scheduler has ended, or
// when ctx ends first, and every wait of it honours both. A call whose context has ended by the time that the loop
// takes it does not run.
func (s *Scheduler) call(ctx context.Context, fn func() error) error {
	result := make(chan error, 1)
	m := msgCall{fn: func() {
		if ctx.Err() != nil {
			result <- context.Cause(ctx)
			return
		}
		result <- fn()
	}}
	select {
	case s.ctl <- m:
	case <-s.stopped:
		return ErrSchedulerEnded
	case <-ctx.Done():
		return context.Cause(ctx)
	}
	select {
	case err := <-result:
		return err
	case <-s.stopped:
		select {
		case err := <-result:
			return err
		default:
			return ErrSchedulerEnded
		}
	case <-ctx.Done():
		select {
		case err := <-result:
			return err
		default:
			return context.Cause(ctx)
		}
	}
}

// Add makes a source known to the scheduler. It is not read until Want selects it. A source that is not valid, or that
// would be more than MaxSources, is refused and holds nothing. The scheduler keeps the source's Intro and Info as they
// are given: the caller does not change them.
func (s *Scheduler) Add(ctx context.Context, src Source) error {
	return s.call(ctx, func() error { return s.addLocked(src) })
}

// addLocked is Add, in the goroutine of the loop.
func (s *Scheduler) addLocked(src Source) error {
	info := src.Info
	info.ID, info.State = src.ID, signals.StateAvailable
	if info.Validate() != nil {
		return ErrBadSource
	}
	// The entries that the session's tables hold, the retirements that are queued and the replacements that wait are at
	// most the size of the tables: a source is refused while the sink has not taken the retirements that make room.
	if len(s.srcs)+int(s.retiring.Load())+len(s.succ) >= MaxSources {
		return ErrTooManySources
	}
	if _, busy := s.removing[src.Ref]; busy {
		return ErrDuplicateSource
	}
	if err := s.checkSubject(&src.Intro); err != nil {
		return err
	}
	e := s.subjects[src.Intro.Subject]
	def := src.Intro.NewSubject
	if def == nil {
		def = e.def
	}
	sizes, err := entrySizes(&src.Intro, def)
	if err != nil {
		return err
	}
	need := sizes.source
	if e == nil {
		need += sizes.subject
	}
	if s.reserved.Load()+s.held+need > signals.MaxSessionTableBytes {
		return ErrTablesFull
	}
	if err = s.eng.add(src); err != nil {
		return err
	}
	if e == nil {
		e = &subjectEntry{def: def, bytes: sizes.subject}
		s.subjects[src.Intro.Subject] = e
	}
	e.added++
	s.reserved.Add(need)
	st := &sourceState{src: src, bytes: sizes.source}
	if src.FirstLine != "" {
		st.owed = []action{{kind: actLine, level: severity.Info, text: src.FirstLine, owed: true, atEnd: true}}
	}
	s.srcs[src.Ref] = st
	s.summaryDirty = true
	s.apply(s.eng.take())
	return nil
}

// tableSizes is what the entries of a source and of its subject weigh in the tables of a session.
type tableSizes struct{ source, subject int64 }

// entrySizes makes the entries of the source and of its subject as a frame would, and weighs them, as the session's
// tables do, once the text rule has repaired what it repairs. An introduction that no frame could carry is refused.
func entrySizes(in *Introduction, def *NewSubject) (tableSizes, error) {
	b := signals.NewLogs(signals.LogsSpec{})
	subject, err := b.AddSubject(def.PluginID, def.Subject)
	if err != nil {
		return tableSizes{}, ErrBadSource
	}
	if _, err = b.AddSource(in.ID, subject, in.TimesAreSource, in.Labels...); err != nil {
		return tableSizes{}, ErrBadSource
	}
	f, err := b.Frame()
	if err != nil {
		return tableSizes{}, ErrBadSource
	}
	return tableSizes{source: int64(f.Meta.Sources[0].Size()), subject: int64(f.Meta.Subjects[0].Size())}, nil
}

// checkSubject refuses a source whose subject nothing defines, or that defines it as another source did.
func (s *Scheduler) checkSubject(in *Introduction) error {
	e := s.subjects[in.Subject]
	switch {
	case e == nil && in.NewSubject == nil:
		return ErrUnknownSubject
	case e != nil && in.NewSubject != nil && !reflect.DeepEqual(*in.NewSubject, *e.def):
		return ErrSubjectConflict
	}
	return nil
}

// dropSource takes a source that was removed out of what the scheduler holds. A source that no frame introduced holds
// no entry in the tables of the session, and its reservation is given back; one that did is queued for its retirement.
func (s *Scheduler) dropSource(ref SourceRef, st *sourceState) {
	for _, p := range st.parked {
		s.flow.release(ref, remainingCredit(p.m.chunk, p.from))
	}
	st.parked = nil
	e := s.subjects[st.src.Intro.Subject]
	if e != nil {
		e.added--
	}
	if st.introduced {
		s.retiring.Add(1)
		s.removing[ref] = struct{}{}
		s.removals = append(s.removals, removal{ref: ref, st: st})
		return
	}
	s.pendingMarks -= len(st.marks)
	s.reserved.Add(-st.bytes)
	if e != nil && e.added == 0 && e.live == 0 {
		delete(s.subjects, st.src.Intro.Subject)
		s.reserved.Add(-e.bytes)
	}
}

// flushRemovals writes the lifecycle lines of the sources that were removed and queues their retirements, one removal
// at a time, in order, while the output has room.
func (s *Scheduler) flushRemovals() {
	for len(s.removals) > 0 {
		if !s.hasRoom() {
			return
		}
		r := s.removals[0]
		if !s.flushMarks(r.ref, r.st, false) {
			return
		}
		s.removals[0] = removal{}
		if s.removals = s.removals[1:]; len(s.removals) == 0 {
			s.removals = nil
		}
		delete(s.removing, r.ref)
		s.retire(r)
	}
}

// retire queues the retirement of a source that was introduced, after its lines.
func (s *Scheduler) retire(r removal) {
	item := retireItem{source: r.ref, subject: r.st.src.Intro.Subject, srcBytes: r.st.bytes}
	if e := s.subjects[item.subject]; e != nil {
		e.live--
		item.releaseSubject = e.live == 0
		if e.added == 0 && e.live == 0 {
			delete(s.subjects, item.subject)
			item.subjectBytes = e.bytes
		}
	}
	s.sealBatch()
	s.push(outItem{retire: &item})
}

// remainingCredit is the flow credit of the rows of a chunk from the row `from`, which have not been given to a batch.
func remainingCredit(c *Chunk, from int) int64 {
	if from == 0 {
		return c.Credit()
	}
	var credit int64
	for i := from; i < c.Len(); i++ {
		credit += LineCredit(c.Row(i).Len)
	}
	return credit
}

// Want says whether the selection covers a source and whether it includes it.
func (s *Scheduler) Want(ctx context.Context, ref SourceRef, selected, pinned bool) error {
	return s.call(ctx, func() error {
		s.eng.want(SourceWant{Ref: ref, Selected: selected, Pinned: pinned})
		s.apply(s.eng.take())
		return nil
	})
}

// SetLimit changes how many sources stream at once, up to the ceiling.
func (s *Scheduler) SetLimit(ctx context.Context, n int) error {
	return s.call(ctx, func() error {
		s.eng.setLimit(n)
		s.summaryDirty = true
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
			s.summaryDirty = true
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
		st.caughtUp = true
		s.deferred[ref] = struct{}{}
	}
}

// afterChange sends what was held back as far as the output has room, and reports the end of a session that has run out
// of work, once everything that was held back has gone.
func (s *Scheduler) afterChange() bool {
	if s.flow.waiting() > 0 {
		// A reader waits for credit, and the lines in the batch that is open hold some: they go, and give it back when
		// the sink has taken them, without waiting for the deadline of the batch.
		s.sealBatch()
	}
	s.advanceSuccessors()
	s.flushRemovals()
	s.flushDeferred()
	s.flushStates()
	s.flushSession()
	if s.idle() && !s.sessionPending() {
		s.sealBatch()
		s.push(outItem{event: &signals.SessionEvent{Kind: signals.SessionEnded, Cause: signals.EndCompleted}})
		return true
	}
	return false
}

// hasRoom reports whether the output has room for what may be held back: fewer than maxQueuedOutput items and
// maxQueuedOutputBytes bytes wait in it. When it has none it says that the loop waits, so that the sender wakes it when
// the output has drained: what is held back is never left until something else happens.
func (s *Scheduler) hasRoom() bool {
	if s.outRoom() {
		return true
	}
	s.gated.Store(true)
	// The sender may have taken an item before the flag was up: look again, now that it will see the flag.
	if s.outRoom() {
		s.gated.Store(false)
		return true
	}
	return false
}

func (s *Scheduler) outRoom() bool {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	return len(s.out) < maxQueuedOutput && s.outSize < maxQueuedOutputBytes
}

// flushDeferred writes the lifecycle lines of the sources, and reports that they caught up, as far as the output has
// room.
func (s *Scheduler) flushDeferred() {
	for ref := range s.deferred {
		st := s.srcs[ref]
		if st == nil {
			delete(s.deferred, ref)
			continue
		}
		if !s.drainParked(st) || !s.flushMarks(ref, st, false) || !s.flushCaughtUp(st) {
			return
		}
		delete(s.deferred, ref)
	}
}

// flushCaughtUp reports that a source caught up, if it is held back, and says whether it has been. The report seals
// the batch, so that it comes after the lines that were put in it, and the lines that are put in after it come after
// it. When the output has no room it stays held back, and the lines that come after it wait with it.
func (s *Scheduler) flushCaughtUp(st *sourceState) bool {
	if !st.caughtUp {
		return true
	}
	if !s.hasRoom() {
		s.deferred[st.src.Ref] = struct{}{}
		return false
	}
	st.caughtUp = false
	s.report(signals.SessionEvent{Kind: signals.SessionCaughtUp, SourceID: st.src.ID})
	return true
}

// drainParked puts in the batch the lines of a source that waited behind its report of having caught up, once the
// report has gone, and says whether none is left waiting.
func (s *Scheduler) drainParked(st *sourceState) bool {
	if !s.flushCaughtUp(st) {
		return false
	}
	for len(st.parked) > 0 {
		p := st.parked[0]
		if next := s.processChunk(p.m, p.from); next >= 0 {
			st.parked[0].from = next
			return false
		}
		st.parked[0] = parkedChunk{}
		st.parked = st.parked[1:]
		if !s.flushCaughtUp(st) {
			return false
		}
	}
	st.parked = nil
	return true
}

// flushMarks writes the lifecycle lines of a source that wait, ahead of what is written after them, and says whether
// all of them are written. It stops when the output has no room, unless force says that they are to go whatever: the
// lines of one source are at most maxMarksPerSource.
func (s *Scheduler) flushMarks(ref SourceRef, st *sourceState, force bool) bool {
	if st.lost > 0 {
		if !force && !s.hasRoom() {
			return false
		}
		st.lost = 0
		s.addLine(Lifecycle(ref, severity.Warning, "some lifecycle lines were not kept", s.clock.Now().UnixMicro(), false), 0)
	}
	for len(st.marks) > 0 {
		if !force && !s.hasRoom() {
			return false
		}
		m := st.marks[0]
		st.marks = st.marks[:copy(st.marks, st.marks[1:])]
		s.pendingMarks--
		s.addLine(Lifecycle(ref, m.level, m.text, m.ts, false), 0)
	}
	return true
}

// flushStates reports the sources whose state changed, as far as the output has room: while it has none the sources
// stay on the list, which MaxSources bounds, and a source that changed again is reported once, as it is when the output
// has drained.
func (s *Scheduler) flushStates() {
	for ref := range s.dirty {
		if !s.hasRoom() {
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
		in := st.src.Intro
		if e := s.subjects[in.Subject]; e != nil {
			// Whichever source of a subject reaches a frame first introduces it, with the definition that Add took.
			in.NewSubject = e.def
			e.live++
		}
		intro = &in
	}
	for _, b := range s.batch.Add(line, credit, intro, s.clock.Now()) {
		s.push(outItem{batch: &b})
	}
}

// marker holds a lifecycle line of a source until the output has room for it, with the time ts, or the time that it is
// made when ts is zero. A source holds at most maxMarksPerSource of them and all the sources maxPendingMarks, and a
// line past either is not kept, and the next line that is written says that some were not.
func (s *Scheduler) marker(ref SourceRef, level severity.Severity, text string, ts int64) {
	st := s.srcs[ref]
	if st == nil {
		return
	}
	s.deferred[ref] = struct{}{}
	if len(st.marks) >= maxMarksPerSource || s.pendingMarks >= maxPendingMarks {
		st.lost++
		return
	}
	if ts == 0 {
		ts = s.clock.Now().UnixMicro()
	}
	st.marks = append(st.marks, mark{level: level, text: text, ts: ts})
	s.pendingMarks++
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
	case errors.Is(controlCause(err), ErrReplayUnknown):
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

// onChunk puts the lines that a reader read in the batch, and moves the source's resume point. A chunk of a source
// that holds a report that must come before its lines waits behind it.
func (s *Scheduler) onChunk(m msgChunk) {
	if st := s.srcs[m.ref]; st != nil && (len(st.parked) > 0 || st.caughtUp) {
		st.parked = append(st.parked, parkedChunk{m: m})
		s.deferred[m.ref] = struct{}{}
		return
	}
	if next := s.processChunk(m, 0); next >= 0 {
		st := s.srcs[m.ref]
		st.parked = append(st.parked, parkedChunk{m: m, from: next})
		s.deferred[m.ref] = struct{}{}
	}
}

// processChunk puts the rows of a chunk from row `from` in the batch, and moves the source's resume point. The credit
// of a chunk goes back when its lines have been sent, or at once when the chunk is of a reader that was stopped. When
// the last line of the replay has been put in and the report of having caught up cannot be sent, it returns the row
// that comes after it, which must wait for the report: -1 is a chunk that is all done.
func (s *Scheduler) processChunk(m msgChunk, from int) int {
	c := m.chunk
	if !s.eng.live(m.ref, m.gen) {
		s.flow.release(m.ref, remainingCredit(c, from))
		return -1
	}
	st := s.srcs[m.ref]
	var slack int64
	if from == 0 {
		var rows int64
		for i := range c.Len() {
			rows += LineCredit(c.Row(i).Len)
		}
		slack = c.Credit() - rows
	}
	origin := signals.OriginCurrent
	if s.cfg.Previous {
		origin = signals.OriginPrevious
	}
	for i := from; i < c.Len(); i++ {
		row := c.Row(i)
		s.writeOwed(m.ref, row.Time, true)
		if row.Gap {
			s.marker(m.ref, severity.Warning, "some lines may be missing", row.Time)
		}
		credit := LineCredit(row.Len)
		if i == 0 {
			credit += slack
		}
		s.flushMarks(m.ref, st, true)
		s.addLine(c.Line(i, m.ref, origin), credit)
		if row.Last {
			s.apply([]action{{kind: actCaughtUp, ref: m.ref}})
		}
		s.eng.delivered(m.ref, m.gen, row.Time)
		if row.Last && !s.flushCaughtUp(st) {
			if i+1 < c.Len() {
				return i + 1
			}
			return -1
		}
	}
	return -1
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
	if t, ok := s.summaryDeadline(); ok && (!have || t.Before(at)) {
		at, have = t, true
	}
	if t, ok := s.eng.deadline(); ok && (!have || t.Before(at)) {
		at, have = t, true
	}
	if t, ok := s.successorDeadline(); ok && (!have || t.Before(at)) {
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
	s.outSize += it.size()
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

// outBytes is what the queued output weighs.
func (s *Scheduler) outBytes() int {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	return s.outSize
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
			s.outSize -= it.size()
			room := len(s.out) < maxQueuedOutput && s.outSize < maxQueuedOutputBytes
			s.outMu.Unlock()
			if room && s.gated.CompareAndSwap(true, false) {
				select {
				case s.drained <- struct{}{}:
				default:
				}
			}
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

// sendRetire reports the retirement of a source, and of its subject when it was the last that named it, in the numbers
// that the session gave them, and frees them in the numbering. A source that no frame numbered has nothing to retire.
func (s *Scheduler) sendRetire(r *retireItem) error {
	defer s.retiring.Add(-1)
	defer s.reserved.Add(-(r.srcBytes + r.subjectBytes))
	n, ok := s.num.sources[r.source]
	if !ok {
		return nil
	}
	retired := signals.Retirement{Sources: []uint32{n}}
	var subjects []SubjectRef
	if sn, held := s.num.subjects[r.subject]; held && r.releaseSubject {
		retired.Subjects = []uint32{sn}
		subjects = []SubjectRef{r.subject}
	}
	if err := s.cfg.Sink.Report(s.ctx, signals.SessionEvent{Kind: signals.SessionRetired, Retired: retired}); err != nil {
		return err
	}
	s.num.Retire([]SourceRef{r.source}, subjects)
	return nil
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
		if it.retire != nil {
			if err := s.sendRetire(it.retire); err != nil {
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
