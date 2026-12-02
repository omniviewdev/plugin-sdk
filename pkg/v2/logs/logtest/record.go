package logtest

import (
	"slices"
	"sync"
	"testing"

	logsv2 "github.com/omniviewdev/plugin-sdk/pkg/v2/logs"
)

// Line is a line a session sent, with its source resolved from the table of its batch.
type Line struct {
	Source logsv2.SourceRef
	// Text is the content of the line, system lines included (see Origin).
	Text            string
	TimestampMicros int64
	Level           logsv2.LogLevel
	Origin          logsv2.LogLineOrigin
	Replay          bool
	// Batch numbers the batch that carried the line, from 1.
	Batch int
}

// Batch is a batch a session sent: the table entries it introduced, and its lines.
type Batch struct {
	Entries []logsv2.SourceEntry
	Lines   []Line
}

// recorder consumes the output of a manager and checks the invariants of the wire as it goes: a
// batch is not empty and not over its bounds, an n is described once and before it is used.
type recorder struct {
	t testing.TB

	mu      sync.Mutex
	table   map[uint32]logsv2.SourceEntry
	batches []Batch
	lines   []Line
	events  []logsv2.Event
	state   map[string]logsv2.SourceInfo
}

func newRecorder(t testing.TB) *recorder {
	return &recorder{t: t, table: map[uint32]logsv2.SourceEntry{}, state: map[string]logsv2.SourceInfo{}}
}

// run records the output until stop closes.
func (r *recorder) run(out <-chan logsv2.StreamOutput, stop <-chan struct{}) {
	for {
		select {
		case o := <-out:
			r.record(o)
		case <-stop:
			return
		}
	}
}

func (r *recorder) record(o logsv2.StreamOutput) {
	r.mu.Lock()
	if b := o.Batch; b != nil {
		r.recordBatch(b)
	}
	if ev := o.Event; ev != nil {
		r.events = append(r.events, *ev)
		if ev.Type == logsv2.EventSourceState {
			r.state[ev.Source.Ref.ID] = ev.Source
		}
	}
	r.mu.Unlock()
	changed.broadcast()
}

// recordBatch is called with the lock held.
func (r *recorder) recordBatch(b *logsv2.LogLineBatch) {
	if len(b.Lines) == 0 || len(b.Lines) > logsv2.MaxBatchLines {
		r.t.Errorf("logtest: a batch holds %d lines, and must hold between 1 and %d", len(b.Lines), logsv2.MaxBatchLines)
	}
	size := 0
	for i := range b.Lines {
		size += len(b.Lines[i].Content)
	}
	if size > logsv2.MaxBatchBytes && len(b.Lines) > 1 {
		r.t.Errorf("logtest: a batch of %d lines holds %d bytes of content, over %d", len(b.Lines), size, logsv2.MaxBatchBytes)
	}
	batch := Batch{Entries: slices.Clone(b.Sources)}
	number := len(r.batches) + 1
	for _, e := range b.Sources {
		if _, dup := r.table[e.N]; dup {
			r.t.Errorf("logtest: n %d is described twice", e.N)
		}
		r.table[e.N] = e
	}
	for i := range b.Lines {
		l := &b.Lines[i]
		e, ok := r.table[l.N]
		if !ok {
			r.t.Errorf("logtest: a line uses n %d before a batch described it", l.N)
		}
		line := Line{
			Source: e.Ref, Text: string(l.Content), TimestampMicros: l.TimestampMicros,
			Level: l.Level, Origin: l.Origin, Replay: l.Replay, Batch: number,
		}
		batch.Lines = append(batch.Lines, line)
		r.lines = append(r.lines, line)
	}
	r.batches = append(r.batches, batch)
}

func (r *recorder) allLines() []Line {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.lines)
}

func (r *recorder) texts(id string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for i := range r.lines {
		if r.lines[i].Source.ID == id {
			out = append(out, r.lines[i].Text)
		}
	}
	return out
}

func (r *recorder) eventsOf(t logsv2.EventType) []logsv2.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []logsv2.Event
	for _, e := range r.events {
		if e.Type == t {
			out = append(out, e)
		}
	}
	return out
}

func (r *recorder) batchList() []Batch {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.batches)
}

func (r *recorder) stateOf(id string) (logsv2.SourceInfo, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	info, ok := r.state[id]
	return info, ok
}
