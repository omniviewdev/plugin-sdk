package logsv2

import (
	"fmt"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

// BenchmarkFollow100Sources measures the follow path at the size the SDK admits by default: one
// session of 100 sources that all stream, each fed a burst of lines per iteration through the
// real manager, scheduler, batcher and flow control. The consumer only counts. The clock is
// fake and moves only to send the batch that is still waiting for its delay.
//
//	go test ./pkg/v2/logs -run '^$' -bench Follow100Sources -benchtime 3x
func BenchmarkFollow100Sources(b *testing.B) {
	const sources, burst = 100, 100
	r := newRig(b, manySources(sources), withoutRecorder())
	r.start(withLimit(sources), withFollow(true))

	var delivered atomic.Int64
	go func() {
		for o := range r.rawOut {
			if o.Batch != nil {
				delivered.Add(int64(len(o.Batch.Lines)))
			}
		}
	}()
	// The openings are paced by the start rate: let the clock pass until every source streams.
	for r.totalOpens() < sources {
		r.advance(StartInterval)
		runtime.Gosched()
	}
	streams := make([]*fakeStream, sources)
	for i := range streams {
		streams[i] = r.waitStreams(fmt.Sprintf("s%02d", i+1), 1)
	}

	b.ReportAllocs()
	b.ResetTimer()
	var target int64
	for range b.N {
		for _, s := range streams {
			for j := range burst {
				s.Feed("2026-01-01T00:00:00Z line " + fmt.Sprint(j))
			}
		}
		target += sources * burst
		for delivered.Load() < target {
			r.advance(BatchDelay)
			runtime.Gosched()
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(target)/max(b.Elapsed(), time.Nanosecond).Seconds(), "lines/s")
}
