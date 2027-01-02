package logs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// The benchmarks have the names of logs v2's, so that the comparison suite pairs each with its twin. None asserts a
// number.

// lineGen is a stream of lines that never ends and never blocks: each read gives up to per lines.
type lineGen struct {
	line []byte
	per  int
}

func newLineGen(per int) *lineGen {
	line := "2026-01-01T00:00:00.123456Z GET /api/v1/orders/000001 200 served from the cache\n"
	return &lineGen{line: []byte(line), per: per}
}

func (g *lineGen) Read(p []byte) (int, error) {
	n := 0
	for range g.per {
		if n+len(g.line) > len(p) {
			break
		}
		n += copy(p[n:], g.line)
	}
	if n == 0 {
		return 0, io.ErrShortBuffer
	}
	return n, nil
}

func (g *lineGen) Close() error { return nil }

// countSink counts the rows that it is given, and closes reached when they are at least target.
type countSink struct {
	mu      sync.Mutex
	seq     uint64
	subj    uint32
	src     uint32
	rows    atomic.Int64
	target  int64
	reached chan struct{}
	once    sync.Once
	out     chan<- signals.Frame // a shared output, when there is one
}

func (s *countSink) Next() signals.Stream {
	s.mu.Lock()
	defer s.mu.Unlock()
	return signals.Stream{Seq: s.seq + 1, FirstSubject: s.subj, FirstSource: s.src}
}

func (s *countSink) Send(ctx context.Context, f signals.Frame) error {
	s.mu.Lock()
	s.seq++
	s.subj += uint32(len(f.Meta.Subjects))
	s.src += uint32(len(f.Meta.Sources))
	s.mu.Unlock()
	if s.out != nil {
		select {
		case s.out <- f:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
	if s.rows.Add(int64(f.Rows)) >= s.target && s.reached != nil {
		s.once.Do(func() { close(s.reached) })
	}
	return nil
}

func (s *countSink) Report(context.Context, signals.SessionEvent) error { return nil }

func benchSource(ref SourceRef, per int) Source {
	id := "s" + strconv.Itoa(int(ref))
	intro := Introduction{
		Source: ref, ID: id, Subject: SubjectRef(ref), NewSubject: &NewSubject{PluginID: "p", Subject: podSubject(id)},
	}
	return Source{
		Ref: ref, ID: id, Intro: intro,
		Open: func(context.Context, StreamRequest) (io.ReadCloser, error) { return newLineGen(per), nil },
	}
}

// BenchmarkFollow measures the lines that a session delivers while it follows, with one, twenty and a hundred sources
// that each give one line or a hundred with each read.
//
//	go test ./pkg/signals/logs -run '^$' -bench '^BenchmarkFollow$' -benchtime 500ms -count 5
//
//nolint:gocognit // The sources and the reads that a row of the suite is made of.
func BenchmarkFollow(b *testing.B) {
	for _, sources := range []int{1, 20, 100} {
		for _, per := range []int{1, 100} {
			b.Run(fmt.Sprintf("%dsources/%d-line", sources, per), func(b *testing.B) {
				sink := &countSink{target: int64(b.N), reached: make(chan struct{})}
				s, err := New(Config{Sink: sink, Follow: true, Limit: sources, Ceiling: sources, Jitter: identity})
				if err != nil {
					b.Fatal(err)
				}
				ctx, cancel := context.WithCancelCause(b.Context())
				done := make(chan error, 1)
				go func() { done <- s.Run(ctx) }()
				for i := range sources {
					ref := SourceRef(i + 1)
					if addErr := s.Add(ctx, benchSource(ref, per)); addErr != nil {
						b.Fatal(addErr)
					}
					if wantErr := s.Want(ctx, ref, true, false); wantErr != nil {
						b.Fatal(wantErr)
					}
				}
				b.ReportAllocs()
				b.ResetTimer()
				<-sink.reached
				b.StopTimer()
				cancel(context.Canceled)
				if doneErr := <-done; doneErr != nil && !errors.Is(doneErr, context.Canceled) {
					b.Fatal(doneErr)
				}
			})
		}
	}
}

// directScheduler is a scheduler that is not run: its engine is driven by the benchmark, with sources that stream.
func directScheduler(b *testing.B, sources int) (*Scheduler, *fakeClock) {
	b.Helper()
	clock := newFakeClock()
	s, err := New(Config{
		Sink: &countSink{}, Follow: true, Limit: sources + 1, Ceiling: sources + 1, Clock: clock, Jitter: identity,
	})
	if err != nil {
		b.Fatal(err)
	}
	s.ctx, s.cancel = context.WithCancelCause(b.Context())
	for i := range sources {
		src := benchSource(SourceRef(i+1), 1)
		if addErr := s.eng.add(src); addErr != nil {
			b.Fatal(addErr)
		}
		s.srcs[src.Ref] = &sourceState{src: src}
		s.eng.want(SourceWant{Ref: src.Ref, Selected: true, Pinned: false})
	}
	for {
		for _, a := range s.eng.take() {
			if a.kind == actStart {
				s.eng.opened(a.ref, a.gen, false)
			}
		}
		if len(s.eng.startQ) == 0 {
			break
		}
		clock.Advance(StartInterval)
		s.eng.tick(clock.Now())
	}
	s.eng.take()
	return s, clock
}

// BenchmarkIdle measures a session that streams from a hundred sources and has nothing to do: what the scheduler does
// between messages, and how many deadlines it holds, which is none.
//
//	go test ./pkg/signals/logs -run '^$' -bench '^BenchmarkIdle$' -benchtime 500ms -count 5
func BenchmarkIdle(b *testing.B) {
	s, clock := directScheduler(b, 100)
	b.ReportAllocs()
	for b.Loop() {
		s.afterChange()
		s.armTimer()
	}
	b.ReportMetric(float64(clock.calls()), "timers/session")
}

// BenchmarkStalledHost measures the scheduler's handling of the lines of a chunk while the host sends no credit: the
// batches are queued and nothing is sent.
//
//	go test ./pkg/signals/logs -run '^$' -bench '^BenchmarkStalledHost$' -benchtime 500ms -count 5
func BenchmarkStalledHost(b *testing.B) {
	s, _ := directScheduler(b, 1)
	var chunk Chunk
	var c collector
	r := newLineGen(100)
	buf := make([]byte, 100*len(r.line))
	n, _ := r.Read(buf)
	if err := ReadSource(b.Context(), io.NopCloser(&limitedReader{b: buf[:n]}), Options{}, c.deliver); err != nil {
		b.Fatal(err)
	}
	chunk = *c.all()[0]
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		cp := chunk
		s.onChunk(msgChunk{ref: 1, gen: s.eng.nodes[1].gen, chunk: &cp})
		s.outMu.Lock()
		s.out = nil
		s.outMu.Unlock()
	}
}

// limitedReader gives its bytes once.
type limitedReader struct {
	b []byte
}

func (l *limitedReader) Read(p []byte) (int, error) {
	if len(l.b) == 0 {
		return 0, io.EOF
	}
	n := copy(p, l.b)
	l.b = l.b[n:]
	return n, nil
}

// BenchmarkResume measures the scheduling of a source whose stream breaks and opens again from where it stopped.
//
//	go test ./pkg/signals/logs -run '^$' -bench '^BenchmarkResume$' -benchtime 500ms -count 5
func BenchmarkResume(b *testing.B) {
	for _, sources := range []int{1, 100} {
		b.Run(fmt.Sprintf("%dsources", sources), func(b *testing.B) {
			s, clock := directScheduler(b, sources)
			e := s.eng
			b.ReportAllocs()
			i := 0
			for b.Loop() {
				ref := SourceRef(i%sources + 1)
				i++
				gen := e.nodes[ref].gen
				e.delivered(ref, gen, int64(i))
				e.done(ref, gen, errTransient)
				clock.Advance(ReconnectMaxDelay)
				e.tick(clock.Now())
				for _, a := range e.take() {
					if a.kind == actStart {
						e.opened(a.ref, a.gen, false)
					}
				}
				e.take()
			}
		})
	}
}

// BenchmarkChurn measures sources that come and go: each is added, selected, opened, ended and removed.
//
//	go test ./pkg/signals/logs -run '^$' -bench '^BenchmarkChurn$' -benchtime 500ms -count 5
func BenchmarkChurn(b *testing.B) {
	s, clock := directScheduler(b, 20)
	e := s.eng
	b.ReportAllocs()
	next := SourceRef(1000)
	for b.Loop() {
		next++
		src := benchSource(next, 1)
		if err := e.add(src); err != nil {
			b.Fatal(err)
		}
		e.want(SourceWant{Ref: next, Selected: true, Pinned: false})
		clock.Advance(StartInterval)
		e.tick(clock.Now())
		e.remove(next)
		for _, a := range e.take() {
			if a.kind == actStop {
				e.done(a.ref, a.gen, context.Canceled)
			}
		}
		e.take()
	}
}

// BenchmarkSharedOutput measures eight sessions that share one output of OutputBuffer frames, which one consumer takes.
//
//	go test ./pkg/signals/logs -run '^$' -bench '^BenchmarkSharedOutput$' -benchtime 500ms -count 5
func BenchmarkSharedOutput(b *testing.B) {
	const sessions = 8
	out := make(chan signals.Frame, signals.OutputBuffer)
	reached := make(chan struct{})
	var taken atomic.Int64
	var once sync.Once
	go func() {
		for f := range out {
			if taken.Add(int64(f.Rows)) >= int64(b.N) {
				once.Do(func() { close(reached) })
			}
		}
	}()
	ctx, cancel := context.WithCancelCause(b.Context())
	var running sync.WaitGroup
	for range sessions {
		sink := &countSink{target: int64(b.N) * 2, out: out}
		s, err := New(Config{Sink: sink, Follow: true, Limit: 1, Ceiling: 1, Jitter: identity})
		if err != nil {
			b.Fatal(err)
		}
		running.Add(1)
		go func() {
			defer running.Done()
			_ = s.Run(ctx)
		}()
		ref := SourceRef(1)
		if addErr := s.Add(ctx, benchSource(ref, 100)); addErr != nil {
			b.Fatal(addErr)
		}
		if wantErr := s.Want(ctx, ref, true, false); wantErr != nil {
			b.Fatal(wantErr)
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	<-reached
	b.StopTimer()
	cancel(context.Canceled)
	running.Wait()
	close(out)
}
