package logsv2

import (
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

// The benchmarks of this file measure what a session costs in memory, goroutines and timers, and what the
// sessions of a plugin do to one another, rather than the time of an operation, so each is a scenario that runs
// once and reports what it found as metrics:
//
//	go test ./pkg/v2/logs -run '^$' -bench '^Benchmark(Idle|StalledHost|SharedOutput|Churn|Resume)' -benchtime 1x

// settled is the memory of the process once the garbage is gone.
func settled() runtime.MemStats {
	var stats runtime.MemStats
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&stats)
	return stats
}

// schedulers are the schedulers of every session of the rig's manager.
func (r *rig) schedulers() []*scheduler {
	r.m.mu.RLock()
	defer r.m.mu.RUnlock()
	out := make([]*scheduler, 0, len(r.m.sessions))
	for _, s := range r.m.sessions {
		out = append(out, s.sched)
	}
	return out
}

// advanceAll is advance for a rig with several sessions: every scheduler has armed its timer before the clock
// moves, and has handled what the move made due before it returns.
func (r *rig) advanceAll(d time.Duration) {
	r.t.Helper()
	scheduled := r.schedulers()
	syncAll := func() {
		for _, s := range scheduled {
			for range 2 {
				if err := s.call(func() {}); err != nil {
					r.t.Fatalf("sync: %v", err)
				}
			}
		}
	}
	syncAll()
	r.clock.Advance(d)
	syncAll()
}

// openAll moves the fake clock until every source of every session has opened its stream.
func (r *rig) openAll(total int) {
	r.t.Helper()
	for r.totalOpens() < total {
		r.advanceAll(StartInterval)
		runtime.Gosched()
	}
}

// drain reads the output of a rig built withoutRecorder and counts its lines, and what it counted is what the
// returned counter holds. The reader of the output is this one, so the rig does not start its own.
func (r *rig) drain() *atomic.Int64 {
	var lines atomic.Int64
	r.recorderOn.Store(true)
	go func() {
		for o := range r.rawOut {
			if o.Batch != nil {
				lines.Add(int64(len(o.Batch.Lines)))
			}
		}
	}()
	return &lines
}

// quietStream is the stream of a source that says nothing: a read blocks until the stream is closed.
type quietStream struct {
	reading *atomic.Int64
	closed  chan struct{}
	once    sync.Once
}

func (s *quietStream) Read([]byte) (int, error) {
	s.reading.Add(1)
	<-s.closed
	return 0, io.ErrClosedPipe
}

func (s *quietStream) Close() error {
	s.once.Do(func() { close(s.closed) })
	return nil
}

// BenchmarkIdle opens `sessions` sessions of `sources` sources each, every source streaming and none writing, and
// reports what they cost while nothing happens: the goroutines and the heap of a session (and of a source), the
// timers that wait on the clock, and the share of one CPU that the process uses over a second. The streams of
// this benchmark hold no memory of their own, so the heap is the SDK's.
func BenchmarkIdle(b *testing.B) {
	for _, c := range []struct{ sessions, sources int }{{100, 20}, {100, 100}} {
		b.Run(fmt.Sprintf("sessions=%d/sources=%d", c.sessions, c.sources), func(b *testing.B) {
			var goroutines, timers int
			var heap, stacks int64
			var cpu float64
			for b.Loop() {
				r := newRig(b, manySources(c.sources), withoutRecorder())
				var reading atomic.Int64
				r.kind.onOpen = func(*types.PluginContext, OpenRequest, int) (io.ReadCloser, error) {
					return &quietStream{reading: &reading, closed: make(chan struct{})}, nil
				}
				r.drain()
				before, base := settled(), runtime.NumGoroutine()
				for i := range c.sessions {
					r.start(withOrigin(fmt.Sprintf("w%d", i)), withLimit(int32(c.sources)), withFollow(true))
				}
				total := c.sessions * c.sources
				r.openAll(total)
				for int(reading.Load()) < total {
					runtime.Gosched()
				}
				// The summary of a session that changed is due within SummaryInterval: let it pass, so that what
				// is left is what an idle session holds.
				r.advanceAll(SummaryInterval)
				r.advanceAll(SummaryInterval)
				after := settled()
				goroutines, timers = runtime.NumGoroutine()-base, r.clock.PendingTimers()
				heap, stacks = int64(after.HeapInuse)-int64(before.HeapInuse), int64(after.StackInuse)-int64(before.StackInuse)
				start, begun := processCPU(), time.Now()
				time.Sleep(time.Second)
				cpu = float64(processCPU()-start) / float64(time.Since(begun))
			}
			sessions, sources := float64(c.sessions), float64(c.sessions*c.sources)
			b.ReportMetric(float64(goroutines)/sessions, "goroutines/session")
			b.ReportMetric(float64(timers), "timers")
			b.ReportMetric(float64(heap)/sessions, "heap-B/session")
			b.ReportMetric(float64(heap)/sources, "heap-B/source")
			b.ReportMetric(float64(stacks)/sources, "stack-B/source")
			b.ReportMetric(cpu*100, "idle-cpu-%")
		})
	}
}

// pushStream is the stream of a source that has more lines than anyone reads: a read always fills the buffer
// it is given with lines, and counts the bytes it gave, so that the moment a reader stops reading can be seen.
type pushStream struct {
	unit   []byte
	offset int
	bytes  atomic.Int64
	closed chan struct{}
	once   sync.Once
}

func (s *pushStream) Read(p []byte) (int, error) {
	select {
	case <-s.closed:
		return 0, io.ErrClosedPipe
	default:
	}
	n := 0
	for n < len(p) {
		c := copy(p[n:], s.unit[s.offset:])
		n += c
		s.offset = (s.offset + c) % len(s.unit)
	}
	s.bytes.Add(int64(n))
	return n, nil
}

func (s *pushStream) Close() error {
	s.once.Do(func() { close(s.closed) })
	return nil
}

// pushStreams hands out a pushStream of one line, repeated, to every opening, and remembers them.
type pushStreams struct {
	mu      sync.Mutex
	streams []*pushStream
	line    string
}

func (p *pushStreams) open(*types.PluginContext, OpenRequest, int) (io.ReadCloser, error) {
	s := &pushStream{unit: []byte(p.line + "\n"), closed: make(chan struct{})}
	p.mu.Lock()
	p.streams = append(p.streams, s)
	p.mu.Unlock()
	return s, nil
}

func (p *pushStreams) read() int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	var total int64
	for _, s := range p.streams {
		total += s.bytes.Load()
	}
	return total
}

const benchLine = "2026-01-01T00:00:00Z GET /api/v1/orders/000001 200 served from the cache for the caller"

// BenchmarkStalledHost has the host stop reading the output of a session whose sources have more lines than can
// be read, and reports what the plugin holds when its readers have stopped: the heap, the goroutines, the credit
// of the flow budget that is held and the bytes the streams were read for (a stream is not read after).
func BenchmarkStalledHost(b *testing.B) {
	for _, sources := range []int{20, 100} {
		b.Run(fmt.Sprintf("sources=%d", sources), func(b *testing.B) {
			var heap, stacks int64
			var goroutines int
			var read, used int64
			for b.Loop() {
				r := newRig(b, manySources(sources), withoutRecorder())
				streams := &pushStreams{line: benchLine}
				r.kind.onOpen = streams.open
				before, base := settled(), runtime.NumGoroutine()
				r.start(withLimit(int32(sources)), withFollow(true))
				r.openAll(sources)
				// Nothing reads the output: the readers stop when the budget of the flow is used. Wait for the
				// bytes they read to stop growing.
				last, steady := int64(-1), 0
				for steady < 4 {
					time.Sleep(50 * time.Millisecond)
					if now := streams.read(); now == last {
						steady++
					} else {
						last, steady = now, 0
					}
				}
				after := settled()
				heap, stacks = int64(after.HeapInuse)-int64(before.HeapInuse), int64(after.StackInuse)-int64(before.StackInuse)
				goroutines, read = runtime.NumGoroutine()-base, last
				s := r.sched()
				if err := s.call(func() {
					s.flow.mu.Lock()
					used = s.flow.used
					s.flow.mu.Unlock()
				}); err != nil {
					b.Fatal(err)
				}
				r.startRecorder() // so that the session can say how it ended
			}
			b.ReportMetric(float64(heap)/(1<<20), "heap-MiB")
			b.ReportMetric(float64(stacks)/(1<<20), "stack-MiB")
			b.ReportMetric(float64(goroutines), "goroutines")
			b.ReportMetric(float64(used)/(1<<20), "flow-held-MiB")
			b.ReportMetric(float64(read)/(1<<20), "streams-read-MiB")
		})
	}
}

// BenchmarkSharedOutput runs 4 sessions of 5 sources on one manager, as the sessions of a plugin are, with
// sources that have more lines than anyone reads and one consumer for the output that all of them share (a
// channel of 4). The consumer spends `delay` on every frame of the first session, as a slow consumer does, and
// the benchmark reports the lines a second of that session and of each of the other three.
func BenchmarkSharedOutput(b *testing.B) {
	for _, delay := range []time.Duration{0, 200 * time.Microsecond, 2 * time.Millisecond} {
		b.Run(fmt.Sprintf("slow=%s", delay), func(b *testing.B) {
			const sessions, sources = 4, 5
			var slow, others float64
			for b.Loop() {
				r := newRig(b, manySources(sources), withoutRecorder())
				streams := &pushStreams{line: benchLine}
				r.kind.onOpen = streams.open
				ids := make([]string, sessions)
				for i := range ids {
					ids[i] = r.start(withOrigin(fmt.Sprintf("w%d", i)), withLimit(sources), withFollow(true)).ID
				}
				r.openAll(sessions * sources)
				var first, rest atomic.Int64
				r.recorderOn.Store(true)
				go func() {
					for o := range r.rawOut {
						switch {
						case o.Batch == nil:
						case o.SessionID == ids[0]:
							time.Sleep(delay)
							first.Add(int64(len(o.Batch.Lines)))
						default:
							rest.Add(int64(len(o.Batch.Lines)))
						}
					}
				}()
				window, begun := time.Second, time.Now()
				time.Sleep(window)
				elapsed := time.Since(begun).Seconds()
				slow, others = float64(first.Load())/elapsed, float64(rest.Load())/elapsed
			}
			b.ReportMetric(slow, "slow-session-lines/s")
			b.ReportMetric(others/(sessions-1), "other-session-lines/s")
		})
	}
}

// BenchmarkChurn runs a session of 20 sources through restarts of the instances of its sources ("restart": the
// stream of an instance ends and the source opens the next), and through the replacement of its sources by new
// ones ("replace"), as a deployment that rolls does for hours, and reports what the session keeps of them: the
// sources in its catalog and the rows of its table of sources (one for each instance of a source that wrote a
// line, for the life of the session), and the heap the session holds when the cycles are done, in KiB.
func BenchmarkChurn(b *testing.B) {
	for _, mode := range []string{"restart", "replace"} {
		b.Run(mode, func(b *testing.B) {
			var found churnResult
			for b.Loop() {
				found = runChurn(b, mode)
			}
			b.ReportMetric(float64(found.catalog), "catalog-sources")
			b.ReportMetric(float64(found.table), "table-rows")
			b.ReportMetric(float64(found.heap)/1024, "heap-KiB")
		})
	}
}

const (
	churnSources = 20
	churnCycles  = 2000
)

// churnResult is what a session keeps of its cycles: the sources of its catalog, the rows of its table of
// sources, and the growth of its heap in bytes.
type churnResult struct {
	catalog, table int
	heap           int64
}

// runChurn runs the cycles of one mode against a new session and reports what it kept.
func runChurn(b *testing.B, mode string) churnResult {
	r := newRig(b, manySources(churnSources), withoutRecorder())
	delivered := r.drain()
	streams := &lineStreams{line: []byte(benchLine + "\n"), latest: map[string]*lineStream{}, opened: map[string]int{}}
	r.kind.onOpen = streams.open
	r.start(withLimit(churnSources), withFollow(true))
	r.openAll(churnSources)
	live := make([]string, churnSources)
	for i := range live {
		live[i] = fmt.Sprintf("s%02d", i+1)
	}
	before := settled()
	for i := range churnCycles {
		churnCycle(b, r, streams, live, mode, i)
	}
	for last := int64(-1); last != delivered.Load(); {
		last = delivered.Load()
		r.advanceAll(BatchDelay)
		time.Sleep(20 * time.Millisecond)
	}
	after := settled()
	s := r.sched()
	var found churnResult
	if err := s.call(func() { found.catalog, found.table = len(s.catalog), len(s.tabled) }); err != nil {
		b.Fatal(err)
	}
	found.heap = int64(after.HeapInuse) - int64(before.HeapInuse)
	return found
}

// churnCycle is cycle i: the instance or the source at slot i of the live ones goes, and the next one opens.
func churnCycle(b *testing.B, r *rig, streams *lineStreams, live []string, mode string, i int) {
	k := i % churnSources
	id := live[k]
	var want int
	switch mode {
	case "restart":
		old := streams.get(id)
		want = streams.count(id) + 1
		r.update(src(id, int64(k+1), withInstance(fmt.Sprintf("i-%s-%d", id, i))))
		old.finish() // the stream of the instance that is gone ends, as its container's does
	case "replace":
		r.remove(id)
		streams.forget(id)
		id = fmt.Sprintf("p%05d", i)
		live[k] = id
		r.add(src(id, int64(k+1)))
		want = 1
	}
	// The next instance opens when the session has a start for it: move the clock until it has.
	for tries := 0; streams.count(id) < want; tries++ {
		if tries > 1000 {
			b.Fatalf("%s did not open its next instance", id)
		}
		r.advanceAll(StartInterval)
		runtime.Gosched()
	}
	r.advanceAll(BatchDelay)
	r.kind.forget() // what the fake kind writes down of every opening is not the SDK's
}

// lineStream is the stream of a source that gives one line and then waits until it ends, as the stream of a
// container does when the container is gone, or is closed.
type lineStream struct {
	line     []byte
	given    bool
	end      chan struct{}
	closed   chan struct{}
	endOnce  sync.Once
	stopOnce sync.Once
}

func (s *lineStream) Read(p []byte) (int, error) {
	if !s.given {
		s.given = true
		return copy(p, s.line), nil
	}
	select {
	case <-s.end:
		return 0, io.EOF
	case <-s.closed:
		return 0, io.ErrClosedPipe
	}
}

func (s *lineStream) Close() error {
	s.stopOnce.Do(func() { close(s.closed) })
	return nil
}

func (s *lineStream) finish() { s.endOnce.Do(func() { close(s.end) }) }

// lineStreams hands out a lineStream to every opening and keeps the latest of each source, and how many it opened.
type lineStreams struct {
	mu     sync.Mutex
	line   []byte
	latest map[string]*lineStream
	opened map[string]int
}

func (l *lineStreams) open(_ *types.PluginContext, req OpenRequest, _ int) (io.ReadCloser, error) {
	s := &lineStream{line: l.line, end: make(chan struct{}), closed: make(chan struct{})}
	l.mu.Lock()
	l.latest[req.Ref.ID] = s
	l.opened[req.Ref.ID]++
	l.mu.Unlock()
	return s, nil
}

func (l *lineStreams) get(id string) *lineStream {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.latest[id]
}

func (l *lineStreams) count(id string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.opened[id]
}

func (l *lineStreams) forget(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.latest, id)
	delete(l.opened, id)
}

// forget drops what the kind wrote down of the openings so far.
func (k *fakeKind) forget() {
	k.mu.Lock()
	defer k.mu.Unlock()
	clear(k.opens)
	k.order = k.order[:0]
}

// settledBytes waits until a counter has stopped growing, and returns it.
func settledBytes(n *atomic.Int64) int64 {
	last := int64(-1)
	for steady := 0; steady < 3; {
		time.Sleep(10 * time.Millisecond)
		if now := n.Load(); now == last {
			steady++
		} else {
			last, steady = now, 0
		}
	}
	return last
}

// countedStream counts the bytes a source's stream was read for.
type countedStream struct {
	*fakeStream
	read atomic.Int64
}

func (s *countedStream) Read(p []byte) (int, error) {
	n, err := s.fakeStream.Read(p)
	s.read.Add(int64(n))
	return n, err
}

// BenchmarkResume breaks the stream of a source that has delivered `replay` lines, lets it reconnect, and has the
// plugin's stream give back, as a source does when it is asked for the lines since a point, the lines that
// were delivered before, and then a hundred new ones. It reports what the resume costs: the bytes the resumed
// stream was read for before the new lines came, the lines that reached the consumer twice (none), the time from
// the break to the first resumed line on the clock of the session (a backoff) and the openings it took (2 when
// the resume found its point, 3 when it was cut by the bound of 1,000 lines and the source opened with its tail).
func BenchmarkResume(b *testing.B) {
	for _, replay := range []int{100, ResumeMaxLines - 1, 3 * ResumeMaxLines} {
		b.Run(fmt.Sprintf("replay=%d", replay), func(b *testing.B) {
			var found resumeResult
			for b.Loop() {
				found = runResume(b, replay)
			}
			b.ReportMetric(float64(found.reread), "stream-read-B")
			b.ReportMetric(float64(found.repeated), "repeated-lines")
			b.ReportMetric(float64(found.backoff.Milliseconds()), "backoff-ms")
			b.ReportMetric(float64(found.openings), "openings")
		})
	}
}

// resumeResult is what one resume cost.
type resumeResult struct {
	reread             int64
	repeated, openings int
	backoff            time.Duration
}

// resumeStreams records the streams the kind of a rig opens, in order, and waits for the one at an index.
func resumeStreams(b *testing.B, r *rig) func(i int) *countedStream {
	var mu sync.Mutex
	var resumed []*countedStream
	r.kind.onOpen = func(*types.PluginContext, OpenRequest, int) (io.ReadCloser, error) {
		s := &countedStream{fakeStream: newFakeStream(r.sig)}
		mu.Lock()
		resumed = append(resumed, s)
		mu.Unlock()
		return s, nil
	}
	return func(i int) *countedStream {
		var s *countedStream
		r.sig.await(b, "a stream", func() bool {
			mu.Lock()
			defer mu.Unlock()
			if len(resumed) <= i {
				return false
			}
			s = resumed[i]
			return true
		})
		return s
	}
}

// repeatedLines is how many of the lines the benchmark wrote were delivered more than once.
func repeatedLines(texts []string) int {
	seen := make(map[string]bool)
	repeated := 0
	for _, text := range texts {
		if !strings.HasPrefix(text, "old line") && !strings.HasPrefix(text, "new line") {
			continue
		}
		if seen[text] {
			repeated++
		}
		seen[text] = true
	}
	return repeated
}

// runResume breaks the stream of a source after `replay` lines, resumes it, and reports what that cost.
func runResume(b *testing.B, replay int) resumeResult {
	r := newRig(b, []LogSource{src("a", 1)})
	streamAt := resumeStreams(b, r)
	r.start()
	first := streamAt(0)
	old := make([]string, replay)
	for i := range old {
		old[i] = lineAt(10, i, fmt.Sprintf("old line %06d %s", i, strings.Repeat("x", 60)))
	}
	r.deliver("a", first.fakeStream, old...)

	first.End(errors.New("connection reset"))
	r.waitState("a", StateReconnecting)
	var found resumeResult
	found.backoff = r.waitRetry("a")
	r.advance(found.backoff)
	second := streamAt(1)
	second.Feed(old...)
	found.reread = settledBytes(&second.read)
	fresh := make([]string, 100)
	for i := range fresh {
		fresh[i] = lineAt(11, i, fmt.Sprintf("new line %06d", i))
	}
	if replay <= ResumeMaxLines {
		r.deliver("a", second.fakeStream, fresh...)
	} else {
		r.waitClosed(second.fakeStream) // the resume could not reach its point in a thousand lines
		r.deliver("a", streamAt(2).fakeStream, fresh...)
	}
	found.openings = len(r.kind.opened("a"))
	texts := r.rec.texts("a")
	found.repeated = repeatedLines(texts)
	if !slices.Contains(texts, "new line 000099") {
		b.Fatal("the last new line was not delivered")
	}
	return found
}
