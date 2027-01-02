package logs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// A fake clock whose time is a field and whose deadlines fire when a test says, so that no test waits for time.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []fakeTimer
	afters int
}

type fakeTimer struct {
	at time.Time
	ch chan time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{now: epoch} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.afters++
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- c.now
		return ch
	}
	c.timers = append(c.timers, fakeTimer{at: c.now.Add(d), ch: ch})
	return ch
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	rest := c.timers[:0]
	for _, t := range c.timers {
		if t.at.After(c.now) {
			rest = append(rest, t)
			continue
		}
		t.ch <- c.now
	}
	c.timers = rest
}

// calls is how many deadlines have been armed.
func (c *fakeClock) calls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.afters
}

// recordSink is a session's sink that keeps what it is given, checks every frame against the tables of its session,
// and holds frames back while its gate is closed, as a host without credit does.
type recordSink struct {
	t       testing.TB
	mu      sync.Mutex
	gate    chan struct{}
	seq     uint64
	nSubj   uint32
	nSrc    uint32
	tables  signals.SessionTables
	frames  []signals.Frame
	events  []signals.SessionEvent
	sendErr error
	// reportGate holds the reports back too, as a sink whose output is full does (holdAll).
	reportGate chan struct{}
	// introduced is how many sources the frames introduced.
	introduced atomic.Int64
	// order is what was taken, in order: "frame" or the kind of a report.
	order []string
	// onReport is called, without the lock, with each report before it is taken; what it returns is the result of
	// the report.
	onReport func(signals.SessionEvent) error
}

func newSink(t testing.TB) *recordSink { return &recordSink{t: t} }

func (s *recordSink) Next() signals.Stream {
	s.mu.Lock()
	defer s.mu.Unlock()
	return signals.Stream{Seq: s.seq + 1, FirstSubject: s.nSubj, FirstSource: s.nSrc}
}

func (s *recordSink) Send(ctx context.Context, f signals.Frame) error {
	s.mu.Lock()
	gate := s.gate
	s.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sendErr != nil {
		return s.sendErr
	}
	if err := f.Validate(&s.tables); err != nil {
		return err
	}
	if err := s.tables.Add(&f); err != nil {
		return err
	}
	s.seq++
	s.nSubj += uint32(len(f.Meta.Subjects))
	s.nSrc += uint32(len(f.Meta.Sources))
	s.introduced.Add(int64(len(f.Meta.Sources)))
	s.frames = append(s.frames, f)
	s.order = append(s.order, "frame")
	return nil
}

func (s *recordSink) Report(ctx context.Context, ev signals.SessionEvent) error {
	s.mu.Lock()
	hook, gate := s.onReport, s.reportGate
	s.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
	if hook != nil {
		if err := hook(ev); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ev.Validate(); err != nil {
		return err
	}
	if ev.Kind == signals.SessionRetired {
		if err := s.tables.Retire(ev.Retired); err != nil {
			return err
		}
	}
	s.events = append(s.events, ev)
	s.order = append(s.order, string(ev.Kind))
	return nil
}

// framesInOrder describes what was taken, in order: each frame as the bodies of its lines, and each report as its
// kind.
func (s *recordSink) framesInOrder() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	frame := 0
	for _, what := range s.order {
		if what != "frame" {
			out = append(out, what)
			continue
		}
		f := &s.frames[frame]
		frame++
		bodies := make([]string, 0, f.Rows)
		for row := range f.Rows {
			bodies = append(bodies, string(f.Fields[1].Bytes(row)))
		}
		out = append(out, "frame["+strings.Join(bodies, "|")+"]")
	}
	return out
}

// tableBytes is what the entries of the session's tables weigh.
func (s *recordSink) tableBytes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tables.Bytes()
}

// tableEntries is how many subjects and sources the session's tables hold.
func (s *recordSink) tableEntries() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tables.Entries()
}

// retirements is the retirements that were reported, in order.
func (s *recordSink) retirements() []signals.Retirement {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []signals.Retirement
	for _, ev := range s.events {
		if ev.Kind == signals.SessionRetired {
			out = append(out, ev.Retired)
		}
	}
	return out
}

func (s *recordSink) hold() {
	s.mu.Lock()
	s.gate = make(chan struct{})
	s.mu.Unlock()
}

// holdAll holds the reports back as well as the frames: a sink whose output is full and takes nothing.
func (s *recordSink) holdAll() {
	s.hold()
	s.mu.Lock()
	s.reportGate = s.gate
	s.mu.Unlock()
}

func (s *recordSink) release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reportGate = nil
	if s.gate != nil {
		close(s.gate)
		s.gate = nil
	}
}

func (s *recordSink) bodies() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for i := range s.frames {
		f := &s.frames[i]
		for row := range f.Rows {
			out = append(out, string(f.Fields[1].Bytes(row)))
		}
	}
	return out
}

func (s *recordSink) rows() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int
	for i := range s.frames {
		n += s.frames[i].Rows
	}
	return n
}

func (s *recordSink) states(id string) []signals.SourceState {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []signals.SourceState
	for _, ev := range s.events {
		if ev.Kind == signals.SessionSource && ev.Source.ID == id {
			out = append(out, ev.Source.State)
		}
	}
	return out
}

func (s *recordSink) ended() []signals.SessionEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []signals.SessionEvent
	for _, ev := range s.events {
		if ev.Kind == signals.SessionEnded {
			out = append(out, ev)
		}
	}
	return out
}

// pipeStream is the stream of a source that a test writes to, and says when it was closed.
type pipeStream struct {
	r      *io.PipeReader
	w      *io.PipeWriter
	closed chan struct{}
	once   sync.Once
}

func newPipe() *pipeStream {
	r, w := io.Pipe()
	return &pipeStream{r: r, w: w, closed: make(chan struct{})}
}

func (p *pipeStream) Read(b []byte) (int, error) { return p.r.Read(b) }

func (p *pipeStream) Close() error {
	p.once.Do(func() { close(p.closed) })
	return p.r.Close()
}

func (p *pipeStream) write(s string) {
	_, err := io.WriteString(p.w, s)
	if err != nil && !errors.Is(err, io.ErrClosedPipe) {
		panic(err)
	}
}

// opener is the Open of sources that a test controls: each opening makes a pipe, or fails with the error that is set.
type opener struct {
	mu      sync.Mutex
	err     error
	reqs    []StreamRequest
	streams []*pipeStream
}

func (o *opener) open(_ context.Context, req StreamRequest) (io.ReadCloser, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.reqs = append(o.reqs, req)
	if o.err != nil {
		return nil, o.err
	}
	p := newPipe()
	o.streams = append(o.streams, p)
	return p, nil
}

func (o *opener) stream(i int) *pipeStream {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.streams[i]
}

func (o *opener) opens() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.reqs)
}

func (o *opener) request(i int) StreamRequest {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.reqs[i]
}

// schedRig is a scheduler that runs in a bubble, with its clock and its sink.
type schedRig struct {
	t      *testing.T
	s      *Scheduler
	clock  *fakeClock
	sink   *recordSink
	cancel context.CancelCauseFunc
	done   chan error
	next   SourceRef
}

func startSched(t *testing.T, mutate ...func(*Config)) *schedRig {
	t.Helper()
	r := &schedRig{t: t, clock: newFakeClock(), sink: newSink(t), done: make(chan error, 1)}
	cfg := Config{
		Sink: r.sink, Source: signals.Source{PluginID: "p", ConnectionID: "prod", Native: true}, Clock: r.clock,
		Jitter: identity, Follow: true, Limit: 10, Ceiling: 100,
	}
	for _, m := range mutate {
		m(&cfg)
	}
	s, err := New(cfg)
	require.NoError(t, err)
	r.s = s
	ctx, cancel := context.WithCancelCause(t.Context())
	r.cancel = cancel
	go func() { r.done <- s.Run(ctx) }()
	synctest.Wait()
	return r
}

// source adds a source that o opens, and the selection covers it.
func (r *schedRig) source(id string, o *opener, rank ...int64) SourceRef {
	r.t.Helper()
	ref := r.add(id, o, rank...)
	require.NoError(r.t, r.s.Want(r.t.Context(), ref, true, false))
	return ref
}

// add adds a source that o opens, and that no selection covers.
func (r *schedRig) add(id string, o *opener, rank ...int64) SourceRef {
	r.t.Helper()
	r.next++
	ref := r.next
	src := Source{
		Ref: ref, ID: id, Rank: rank, Open: o.open,
		Intro: Introduction{
			Source: ref, ID: id, Subject: SubjectRef(ref),
			NewSubject: &NewSubject{PluginID: "p", Subject: podSubject("pod-" + id)},
		},
	}
	require.NoError(r.t, r.s.Add(r.t.Context(), src))
	return ref
}

func (r *schedRig) stop() error {
	r.cancel(context.Canceled)
	synctest.Wait()
	select {
	case err := <-r.done:
		return err
	default:
		r.t.Fatal("Run has not returned")
		return nil
	}
}

func ts(micros int, text string) string {
	return fmt.Sprintf("1970-01-01T00:00:00.%06dZ %s\n", micros, text)
}

// An idle session holds no timer: nothing that is waited for is waited for with a deadline.
func TestAnIdleSessionHoldsNoTimer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		require.Zero(t, r.clock.calls(), "a session with no source")
		o := &opener{}
		r.source("a", o)
		synctest.Wait()
		require.Equal(t, 1, o.opens())
		require.Zero(t, r.clock.calls(), "a source that streams and has no line to send holds no deadline")

		o.stream(0).write(ts(1, "one"))
		synctest.Wait()
		require.Equal(t, 1, r.clock.calls(), "a batch that is open has one deadline")
		require.Zero(t, r.sink.rows())
		r.clock.Advance(signals.BatchDelay)
		synctest.Wait()
		require.Equal(t, []string{"one"}, r.sink.bodies())
		require.Equal(t, 1, r.clock.calls(), "the deadline was one, and the session is idle again")
		require.ErrorIs(t, r.stop(), context.Canceled)
	})
}

func TestLinesBecomeFramesThatTheSinkAcceptsAndEntriesAreSentOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		o := &opener{}
		r.source("a", o)
		synctest.Wait()
		o.stream(0).write(ts(1, "one") + ts(2, "two"))
		synctest.Wait()
		r.clock.Advance(signals.BatchDelay)
		synctest.Wait()
		o.stream(0).write(ts(3, "three"))
		synctest.Wait()
		r.clock.Advance(signals.BatchDelay)
		synctest.Wait()
		require.Equal(t, []string{"one", "two", "three"}, r.sink.bodies())
		require.Len(t, r.sink.frames, 2)
		require.Len(t, r.sink.frames[0].Meta.Sources, 1, "the source is introduced in the frame of its first line")
		require.Empty(t, r.sink.frames[1].Meta.Sources, "and not again")
		require.ErrorIs(t, r.stop(), context.Canceled)
	})
}

func TestAFullBatchIsSentWithoutWaitingForTheDelay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		o := &opener{}
		r.source("a", o)
		synctest.Wait()
		var lines strings.Builder
		for i := range signals.MaxBatchRows {
			lines.WriteString(ts(i+1, fmt.Sprintf("line %d", i)))
		}
		o.stream(0).write(lines.String())
		synctest.Wait()
		require.Equal(t, signals.MaxBatchRows, r.sink.rows(), "the hundredth line sent the batch")
		require.ErrorIs(t, r.stop(), context.Canceled)
	})
}

// A host that sends no credit stops the readers, loses no line, and gets every line when it sends credit.
func TestAHostThatStopsReadingStopsTheReaderAndLosesNoLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		r.sink.hold()
		o := &opener{}
		r.source("a", o)
		synctest.Wait()
		const lines = 6000
		payload := strings.Repeat("x", 1000)
		written := make(chan struct{})
		go func() {
			defer close(written)
			for i := range lines {
				o.stream(0).write(ts(i+1, fmt.Sprintf("%05d %s", i, payload)))
			}
		}()
		synctest.Wait()
		select {
		case <-written:
			t.Fatal("the source wrote six megabytes: the reader must have stopped reading")
		default:
		}
		held, _ := r.s.flow.held(0)
		require.LessOrEqual(t, held, int64(SourceBufferBytes+signals.MaxBatchBytes), "the bound of a source and a chunk")
		require.Zero(t, r.sink.rows())

		r.sink.release()
		synctest.Wait()
		<-written
		synctest.Wait()
		r.clock.Advance(signals.BatchDelay)
		synctest.Wait()
		got := r.sink.bodies()
		require.Len(t, got, lines, "no line was dropped")
		for i, body := range got {
			require.True(t, strings.HasPrefix(body, fmt.Sprintf("%05d ", i)), "line %d in order", i)
		}
		require.ErrorIs(t, r.stop(), context.Canceled)
	})
}

// One source that writes without stopping holds at most its share of the credit, so a quiet one is always read.
func TestANoisySourceCannotStarveAQuietOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		r.sink.hold()
		noisy, quiet := &opener{}, &opener{}
		r.source("noisy", noisy)
		quietRef := r.source("quiet", quiet)
		synctest.Wait()
		payload := strings.Repeat("n", 1000)
		go func() {
			for i := range 100_000 {
				noisy.stream(0).write(ts(i%999999+1, payload))
			}
		}()
		synctest.Wait()
		held, share := r.s.flow.held(1)
		require.LessOrEqual(t, share, int64(SourceBufferBytes+signals.MaxBatchBytes))
		require.Positive(t, held)

		quiet.stream(0).write(ts(5, "quiet line"))
		synctest.Wait()
		_, quietHeld := r.s.flow.held(quietRef)
		require.Positive(t, quietHeld, "the quiet source's line was read while the noisy one is at its share")

		r.sink.release()
		synctest.Wait()
		r.clock.Advance(signals.BatchDelay)
		synctest.Wait()
		require.Contains(t, r.sink.bodies(), "quiet line")
		require.ErrorIs(t, r.stop(), context.Canceled)
	})
}

// The breaker, in a running session.

func TestAFailingSourceTripsTheBreakerAndFreesItsSlotWithNoGoroutineLeft(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t, func(c *Config) { c.Limit = 1 })
		o := &opener{err: signals.NotFound(errors.New("gone"))}
		for i := range 5 {
			r.source("s"+strconv.Itoa(i), o, int64(i))
		}
		synctest.Wait()
		require.Equal(t, BreakerThreshold, o.opens(), "three sources failed and no more were opened")
		require.Zero(t, r.s.running.Load(), "no reader runs for a source that failed")
		require.Equal(t, []signals.SourceState{signals.StateConnecting, signals.StateFailed}, dedupe(r.sink.states("s0")))
		require.Equal(t, 1, r.clock.calls(), "an open breaker holds one deadline: its probe")

		o.mu.Lock()
		o.err = nil
		o.mu.Unlock()
		r.clock.Advance(backoff(1, identity))
		synctest.Wait()
		require.Equal(t, BreakerThreshold+1, o.opens(), "the probe is one source")
		require.ErrorIs(t, r.stop(), context.Canceled)
		require.Zero(t, r.s.running.Load())
	})
}

func dedupe(states []signals.SourceState) []signals.SourceState {
	return slices.Compact(slices.Clone(states))
}

func TestAReaderThatPanicsFailsItsSourceAndNoOtherOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		good := &opener{}
		bad := Source{Ref: 1, ID: "bad", Intro: Introduction{Source: 1, ID: "bad", Subject: 1,
			NewSubject: &NewSubject{PluginID: "p", Subject: podSubject("pod")}},
			Open: func(context.Context, StreamRequest) (io.ReadCloser, error) { return panicReader{}, nil }}
		require.NoError(t, r.s.Add(t.Context(), bad))
		require.NoError(t, r.s.Want(t.Context(), 1, true, false))
		r.next = 1
		r.source("good", good)
		synctest.Wait()
		good.stream(0).write(ts(1, "still here"))
		synctest.Wait()
		r.clock.Advance(signals.BatchDelay)
		synctest.Wait()
		require.Contains(t, r.sink.bodies(), "still here")
		require.Contains(t, r.sink.states("bad"), signals.StateFailed)
		require.Contains(t, r.sink.bodies(), "failed: internal error")
		require.ErrorIs(t, r.stop(), context.Canceled)
	})
}

type panicReader struct{}

func (panicReader) Read([]byte) (int, error) { panic("the source's code panicked: SECRETSECRET") }
func (panicReader) Close() error             { return nil }

// Cancellation ends every goroutine, whatever it is waiting for.
func TestCancelEndsEveryGoroutineWhateverItWaitsFor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		r.sink.hold()
		streaming, flowBlocked, opening := &opener{}, &opener{}, &opener{}
		r.source("streaming", streaming)
		r.source("flow", flowBlocked)
		block := make(chan struct{})
		r.next++
		require.NoError(t, r.s.Add(t.Context(), Source{
			Ref: r.next, ID: "opening", Intro: Introduction{
				Source: r.next, ID: "opening", Subject: SubjectRef(r.next),
				NewSubject: &NewSubject{PluginID: "p", Subject: podSubject("pod-opening")},
			},
			Open: func(ctx context.Context, _ StreamRequest) (io.ReadCloser, error) {
				select {
				case <-block:
				case <-ctx.Done():
				}
				return nil, ctx.Err()
			},
		}))
		require.NoError(t, r.s.Want(t.Context(), r.next, true, false))
		_ = opening
		synctest.Wait()
		go func() {
			for i := range 100_000 {
				flowBlocked.stream(0).write(ts(i%999999+1, strings.Repeat("f", 1000)))
			}
		}()
		streaming.stream(0).write(ts(1, "x"))
		synctest.Wait()

		require.ErrorIs(t, r.stop(), context.Canceled)
		require.Zero(t, r.s.running.Load(), "every reader has returned")
		for _, o := range []*opener{streaming, flowBlocked} {
			select {
			case <-o.stream(0).closed:
			default:
				t.Fatal("a stream was left open")
			}
		}
		require.ErrorIs(t, r.s.Add(context.Background(), Source{Ref: 99}), ErrSchedulerEnded)
	})
}

func TestARemovedSourceStopsItsReaderAndTheNextOneStarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t, func(c *Config) { c.Limit = 1 })
		a, b := &opener{}, &opener{}
		refA := r.source("a", a, 1)
		r.source("b", b, 2)
		synctest.Wait()
		require.Equal(t, 1, a.opens())
		require.Zero(t, b.opens())
		require.NoError(t, r.s.Remove(t.Context(), refA))
		synctest.Wait()
		select {
		case <-a.stream(0).closed:
		default:
			t.Fatal("the stream of the removed source was not closed")
		}
		require.Equal(t, 1, b.opens())
		require.ErrorIs(t, r.stop(), context.Canceled)
	})
}

// The sources of a selection open with the same share, the first of them too.
func TestTheSourcesThatAreSelectedTogetherShareTheTailBudgetEqually(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t, func(c *Config) { c.TailBudget = 1000 })
		openers, wants := make([]opener, 5), make([]SourceWant, 5)
		for i := range openers {
			wants[i] = SourceWant{Ref: r.add("s"+strconv.Itoa(i), &openers[i]), Selected: true, Pinned: false}
		}
		require.NoError(t, r.s.Wants(t.Context(), wants))
		synctest.Wait()
		for i := range openers {
			require.EqualValues(t, 200, openers[i].request(0).TailLines, "source %d", i)
		}
		require.ErrorIs(t, r.stop(), context.Canceled)
	})
}

// Reconnecting and resuming, in a running session.
func TestAReconnectOpensWhereTheSourceStoppedAndRepeatsNoLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startSched(t)
		o := &opener{}
		r.source("a", o)
		synctest.Wait()
		o.stream(0).write(ts(10, "one") + ts(20, "two"))
		synctest.Wait()
		require.NoError(t, o.stream(0).w.CloseWithError(errors.New("connection reset")))
		synctest.Wait()
		r.clock.Advance(ReconnectInitialDelay)
		synctest.Wait()
		require.Equal(t, 2, o.opens())
		req := o.request(1)
		require.NotNil(t, req.Resume)
		require.Equal(t, time.UnixMicro(20), req.Resume.After)
		require.Equal(t, 1, req.Resume.SkipAt)
		require.EqualValues(t, ResumeMaxLines, req.TailLines)

		o.stream(1).write(ts(10, "one") + ts(20, "two") + ts(30, "three"))
		synctest.Wait()
		r.clock.Advance(signals.BatchDelay)
		synctest.Wait()
		require.Equal(t, []string{"one", "two", "resumed", "three"}, r.sink.bodies())
		require.ErrorIs(t, r.stop(), context.Canceled)
	})
}

func TestASessionThatDoesNotFollowCompletesAfterItsLastSource(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sink := newSink(t)
		clock := newFakeClock()
		s, err := New(Config{
			Sink: sink, Source: signals.Source{PluginID: "p", ConnectionID: "prod", Native: true}, Clock: clock,
			Jitter: identity, Limit: 10, Ceiling: 100,
		})
		require.NoError(t, err)
		done := make(chan error, 1)
		go func() { done <- s.Run(t.Context()) }()
		synctest.Wait()
		for i, text := range []string{"alpha\n", "beta\n"} {
			ref := SourceRef(i + 1)
			intro := Introduction{
				Source: ref, ID: fmt.Sprint("s", i), Subject: SubjectRef(ref),
				NewSubject: &NewSubject{PluginID: "p", Subject: podSubject(fmt.Sprint("pod", i))},
			}
			text := text
			require.NoError(t, s.Add(t.Context(), Source{
				Ref: ref, ID: fmt.Sprint("s", i), Intro: intro,
				Open: func(context.Context, StreamRequest) (io.ReadCloser, error) {
					return io.NopCloser(strings.NewReader(text)), nil
				},
			}))
			require.NoError(t, s.Want(t.Context(), ref, true, false))
		}
		require.NoError(t, s.Finish(t.Context()))
		synctest.Wait()
		require.NoError(t, <-done, "a session that completes returns nil")
		require.ElementsMatch(t, []string{"alpha", "beta"}, sink.bodies(), "what was queued is sent before the session ends")
		ended := sink.ended()
		require.Len(t, ended, 1)
		require.Equal(t, signals.EndCompleted, ended[0].Cause)
	})
}

// A configuration that is not valid is refused.
func TestAConfigurationThatIsNotValidIsRefused(t *testing.T) {
	good := func() Config {
		return Config{Sink: newSink(t), Limit: 10, Ceiling: 100}
	}
	_, err := New(good())
	require.NoError(t, err)
	for name, mutate := range map[string]func(*Config){
		"no sink":                 func(c *Config) { c.Sink = nil },
		"a limit above the cap":   func(c *Config) { c.Limit = signals.MaxSourceLimitCeiling + 1 },
		"a ceiling above the cap": func(c *Config) { c.Ceiling = signals.MaxSourceLimitCeiling + 1 },
		"a negative limit":        func(c *Config) { c.Limit = -1 },
		"a negative tail budget":  func(c *Config) { c.TailBudget = -1 },
		"a resume not valid":      func(c *Config) { c.Resume = []ResumePoint{{ID: "", After: 1, SkipAt: 1}} },
		"a resume of too many":    func(c *Config) { c.Resume = make([]ResumePoint, MaxResumePoints+1) },
		"a since time out of range": func(c *Config) {
			since := time.UnixMicro(signals.MaxSafeInt + 1)
			c.SinceTime = &since
		},
	} {
		cfg := good()
		mutate(&cfg)
		_, refused := New(cfg)
		require.Error(t, refused, name)
	}
	cfg := good()
	cfg.Limit = 0
	s, err := New(cfg)
	require.NoError(t, err)
	require.Equal(t, signals.DefaultSourceLimit, s.eng.cfg.Limit, "a limit of zero is the default")
}
