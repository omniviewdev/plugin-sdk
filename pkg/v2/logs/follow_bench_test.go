package logsv2

import (
	"bytes"
	"fmt"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

// followLinesPerOp is how many lines one iteration of BenchmarkFollow feeds in all, whatever the number of
// sources: the time of an iteration is then the time of the same number of lines, and what the clock of the
// benchmark costs for each batch that waits for its delay is the same share of every row.
const followLinesPerOp = 10_000

// followReads builds what one iteration feeds each source: its share of followLinesPerOp lines, in reads of
// `read` lines, each read one chunk of the stream. It is built before the timer starts and fed again by every
// iteration, so that what the benchmark counts is what the SDK allocates for a line and never what the
// benchmark allocated to make it.
func followReads(sources, read int) [][][]byte {
	perSource := followLinesPerOp / sources
	out := make([][][]byte, sources)
	for s := range out {
		for first := 0; first < perSource; first += read {
			var chunk bytes.Buffer
			for k := first; k < min(first+read, perSource); k++ {
				fmt.Fprintf(&chunk, "2026-01-01T00:00:00Z line %d\n", k)
			}
			out[s] = append(out[s], chunk.Bytes())
		}
	}
	return out
}

// BenchmarkFollow measures the follow path of one session of 1, 20 or 100 sources (100 is what the SDK admits by
// default) that all stream, each fed through the real manager, scheduler, batcher and flow control. An iteration
// feeds followLinesPerOp lines in all, the sources taking turns, and ends when the consumer has them. A read is
// what one Read of a source's stream returns: one line, as a stream that is read as it is written gives, or a
// hundred, as one that is read in bulk does. The consumer only counts. The clock is fake and moves only to send
// the batch that is still waiting for its delay.
//
// Besides the time of an iteration it reports, for a line: lines/s, the bytes and the allocations the process
// made, and cpu-ns/line, the CPU the whole process used (the benchmark's own feeding and counting, the garbage
// collector and every goroutine of the SDK together), where the system says it.
//
//	go test ./pkg/v2/logs -run '^$' -bench '^BenchmarkFollow$' -benchtime 500ms -count 5
func BenchmarkFollow(b *testing.B) {
	for _, sources := range []int{1, 20, 100} {
		for _, read := range []int{1, 100} {
			name := fmt.Sprintf("sources=%d/read=%d-line", sources, read)
			b.Run(name, func(b *testing.B) { benchmarkFollow(b, sources, read) })
		}
	}
}

// followFeed is what one run of BenchmarkFollow feeds and counts: the streams of the sources, what each is fed in
// an iteration, and the lines the consumer has had so far.
type followFeed struct {
	r         *rig
	streams   []*fakeStream
	reads     [][][]byte
	delivered atomic.Int64
	progress  chan struct{}
	idle      *time.Timer
	target    int64
}

// count is the consumer: it counts the lines of every batch and says that it has.
func (f *followFeed) count() {
	for o := range f.r.rawOut {
		if o.Batch != nil {
			f.delivered.Add(int64(len(o.Batch.Lines)))
			select {
			case f.progress <- struct{}{}:
			default:
			}
		}
	}
}

// iterate feeds every source its reads, and returns when the consumer has all the lines.
func (f *followFeed) iterate() {
	for j := range f.reads[0] {
		for s, stream := range f.streams {
			stream.FeedRaw(f.reads[s][j])
		}
	}
	f.target += followLinesPerOp
	for f.delivered.Load() < f.target {
		// A batch that is not full waits for its delay on a clock that does not move: move it.
		f.idle.Reset(5 * time.Millisecond)
		select {
		case <-f.progress:
		case <-f.idle.C:
			f.r.advance(BatchDelay)
		}
	}
}

func benchmarkFollow(b *testing.B, sources, read int) {
	r := newRig(b, manySources(sources), withoutRecorder())
	r.start(withLimit(int32(sources)), withFollow(true))

	feed := &followFeed{r: r, progress: make(chan struct{}, 1)}
	go feed.count()
	// The openings are paced by the start rate: let the clock pass until every source streams.
	for r.totalOpens() < sources {
		r.advance(StartInterval)
		runtime.Gosched()
	}
	feed.streams = make([]*fakeStream, sources)
	for i := range feed.streams {
		feed.streams[i] = r.waitStreams(fmt.Sprintf("s%02d", i+1), 1)
	}
	feed.reads = followReads(sources, read)
	feed.idle = time.NewTimer(time.Hour)
	defer feed.idle.Stop()

	b.ReportAllocs()
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	cpu := processCPU()
	iterations := 0
	for b.Loop() {
		feed.iterate()
		iterations++
	}
	cpu = processCPU() - cpu
	runtime.ReadMemStats(&after)
	reportFollow(b, iterations, cpu, &before, &after)
}

// reportFollow reports what the iterations of a run cost for a line.
func reportFollow(b *testing.B, iterations int, cpu time.Duration, before, after *runtime.MemStats) {
	lines := float64(iterations) * followLinesPerOp
	b.ReportMetric(lines/max(b.Elapsed(), time.Nanosecond).Seconds(), "lines/s")
	b.ReportMetric(float64(after.TotalAlloc-before.TotalAlloc)/lines, "B/line")
	b.ReportMetric(float64(after.Mallocs-before.Mallocs)/lines, "allocs/line")
	if cpu > 0 {
		b.ReportMetric(float64(cpu.Nanoseconds())/lines, "cpu-ns/line")
	}
}
