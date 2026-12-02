package logsv2

import (
	"container/heap"
	"maps"
	"slices"
	"time"
)

// stateCount sizes the per-state counters; states start at 1.
const stateCount = int(StateRemoved) + 1

// entry is one source of the catalog as the scheduler knows it. Only the scheduler's
// goroutine touches it.
type entry struct {
	ref  SourceRef
	src  LogSource
	text string // searchText of src

	state SourceState
	// failure is the cause of a failed source.
	failCode, failMsg string
	failSeq           uint64
	// endedMsg is the reason a kind gave when it ended the source with an EndedError; it is
	// reported while the source is ended, and forgotten when it leaves that state.
	endedMsg string

	selected, pinned bool

	// heapIdx is the entry's place in the waiting queue; -1 when it is not in it.
	heapIdx int

	// slot is true while the source holds one of the session's slots. A source keeps its
	// slot from the moment it is promoted until its reader has returned, or, for a failure
	// that retries, for as long as it reconnects.
	slot     bool
	stopping bool // the reader was told to stop; the slot is held until it returns
	queued   bool // promoted and waiting for a start token
	run      *reader

	// n names the source's current instance in the lines it sends: one n for each (source,
	// instance), never reused in the session.
	n         uint32
	nInstance string

	// What a resume needs: the lines the source delivered of the instance it opened last. A new
	// instance starts with none of it, and has no resume point until it has delivered a line of its own.
	lastTS    int64 // epoch microseconds of the last timestamped line delivered
	skipAt    int   // lines delivered at lastTS
	delivered int64
	// fromStart is set when the instance opened last opened as a restart, a later instance of the
	// source: while it has delivered no line its openings read it from its start.
	fromStart      bool
	everOpened     bool
	openedInstance string

	// retry state of a source that reconnects.
	attempts int
	retryAt  time.Time // zero: no retry is scheduled
	// restartReason is the plugin's text for the restart a new instance asked for.
	restartReason string
	// tailNext makes the next opening one with the source's tail: a resume was cut.
	tailNext bool

	evicted bool

	// emitted is what the stream last said about the source; valid when it has said anything.
	emitted      SourceInfo
	emittedValid bool
	dirty        bool
}

func newEntry(ref SourceRef, src LogSource) *entry {
	return &entry{ref: ref, src: src, text: searchText(&src), heapIdx: -1}
}

// normalizeSource copies what a resolver gave, so that the plugin cannot change the catalog.
func normalizeSource(src LogSource) LogSource {
	src.Labels = maps.Clone(src.Labels)
	src.Rank = slices.Clone(src.Rank)
	if src.Label == "" {
		src.Label = src.ID
	}
	return src
}

// sourceEqual reports whether two descriptions of a source say the same.
func sourceEqual(a, b *LogSource) bool {
	return a.ID == b.ID && a.Kind == b.Kind && a.Label == b.Label && a.Default == b.Default &&
		a.Instance == b.Instance && slices.Equal(a.Rank, b.Rank) && maps.Equal(a.Labels, b.Labels)
}

// infoEqual reports whether two reports of a source say the same.
func infoEqual(a, b *SourceInfo) bool {
	return a.Ref == b.Ref && a.Kind == b.Kind && a.Label == b.Label && a.Default == b.Default &&
		a.State == b.State && a.WaitingReason == b.WaitingReason && a.FailureCode == b.FailureCode &&
		a.FailureMessage == b.FailureMessage && a.EndedMessage == b.EndedMessage && a.Selected == b.Selected &&
		a.Pinned == b.Pinned && maps.Equal(a.Labels, b.Labels)
}

// before reports whether a streams before b: pins first, then rank, then id.
func (e *entry) before(o *entry) bool {
	return compareStreamingOrder(e.pinned, e.src.Rank, e.ref, o.pinned, o.src.Rank, o.ref) < 0
}

// waitHeap is the queue of waiting sources, the one that streams first on top.
type waitHeap []*entry

func (h waitHeap) Len() int           { return len(h) }
func (h waitHeap) Less(i, j int) bool { return h[i].before(h[j]) }
func (h waitHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].heapIdx, h[j].heapIdx = i, j
}
func (h *waitHeap) Push(x any) {
	e := x.(*entry)
	e.heapIdx = len(*h)
	*h = append(*h, e)
}
func (h *waitHeap) Pop() any {
	old := *h
	n := len(old)
	e := old[n-1]
	old[n-1] = nil
	*h = old[:n-1]
	e.heapIdx = -1
	return e
}

func (h *waitHeap) push(e *entry) { heap.Push(h, e) }
func (h *waitHeap) pop() *entry   { return heap.Pop(h).(*entry) }
func (h *waitHeap) fix(e *entry)  { heap.Fix(h, e.heapIdx) }
func (h *waitHeap) remove(e *entry) {
	heap.Remove(h, e.heapIdx)
}
