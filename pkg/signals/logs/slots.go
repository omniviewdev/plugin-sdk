package logs

import (
	"container/heap"
	"context"
	"errors"
	"io"
	"slices"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// The bounds of the slots of a session: how fast it opens its sources, how it backs off, and when it stops trying. Each
// is logs v2's, with the name of its constant in this package's comment.
const (
	// BreakerThreshold is how many permanent failures of one class in a row hold promotions back. It is logs v2's
	// BreakerThreshold.
	BreakerThreshold = 3
	// StartBurst is how many sources a session opens at once. It is logs v2's StartBurst.
	StartBurst = 10
	// StartInterval is the time between the openings of a session after its burst: ten each second. It is logs v2's
	// StartInterval.
	StartInterval = 100 * time.Millisecond
	// ReconnectInitialDelay is the first backoff of a source that reconnects. It is logs v2's.
	ReconnectInitialDelay = time.Second
	// ReconnectMaxDelay is the longest backoff. It is logs v2's.
	ReconnectMaxDelay = 30 * time.Second
	// MaxAttemptsWithoutFollow is how many attempts a session that does not follow gives a source that keeps failing
	// with a transient error before it fails the source. A session that follows retries for as long as the source is
	// selected. It is logs v2's.
	MaxAttemptsWithoutFollow = 5
	// StableAfter is how long a stream must have been open for its next failure to start the backoff over. It is logs
	// v2's.
	StableAfter = 30 * time.Second
	// MinTailLines is the least that a source's share of the tail budget comes to. It is logs v2's.
	MinTailLines = 50
	// MaxReasonBytes bounds the text that a source gives for the end of its stream, which a session reports. Text
	// beyond it is cut where a character ends. It is logs v2's MaxReasonBytes.
	MaxReasonBytes = 256

	// MaxSources bounds the sources that a session schedules, whatever their state. A source that would be one more is
	// refused with ErrTooManySources and holds nothing. It is the bound of the tables of a session.
	MaxSources = signals.MaxSessionTableEntries
	// MaxSourceRankValues bounds the values of the rank of a source. It is logs v2's MaxSourceRank.
	MaxSourceRankValues = 16
	// SourceBufferBytes is what a source may hold of the session's credit at once: a quarter of it, so that a source
	// that is noisy leaves room for at least three others.
	SourceBufferBytes = signals.FlowBudgetBytes / 4
	// maxQueuedOutput is how many items may wait in the output of a session before the reports of its sources are
	// held back: the sources stay on the list of those that changed, which is bounded by MaxSources, and their
	// reports go when the queue has gone down. It is logs v2's maxQueuedFrames.
	maxQueuedOutput = 64
	// maxQueuedOutputBytes is how many bytes may wait in the output before the same things are held back.
	maxQueuedOutputBytes = 1 << 20
	// maxPendingMarks is how many lifecycle lines of all the sources may wait for room in the output, and
	// maxMarksPerSource how many of one: a line past either is not kept and is counted.
	maxPendingMarks   = 256
	maxMarksPerSource = 8
	// outLineBytes and outEventBytes are what a line and a report weigh in the output, beyond the bodies.
	outLineBytes  = 64
	outEventBytes = 4096
	// stateKinds is how many states a source has.
	stateKinds = 9
)

// Clock is the time that a scheduler reads and waits on. After is a one-shot deadline, which the scheduler arms for the
// earliest thing that is due and only while something is: a scheduler that has nothing to wait for never calls it.
// Production code uses the real clock (RealClock), and tests drive their own by hand.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

// RealClock is the wall clock.
type RealClock struct{}

// Now is the time.
func (RealClock) Now() time.Time { return time.Now() }

// After is a channel that receives once, after d.
func (RealClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Resume is the point that a stream is asked to go on from.
type Resume struct {
	After  time.Time
	SkipAt int
}

// StreamRequest describes the stream to open for a source.
type StreamRequest struct {
	// Ref and ID name the source.
	Ref SourceRef
	ID  string
	// Follow and Previous are those of the session.
	Follow, Previous bool
	// TailLines is how many of the last lines to start with: the source's share of the tail budget, ResumeMaxLines for
	// a resume, and zero for no tail.
	TailLines int64
	// SinceTime is the time to read from, or nil. A resume sets it to the time of the last line delivered.
	SinceTime *time.Time
	// Resume is set when the stream goes on where the source stopped.
	Resume *Resume
}

// Source is what the scheduler needs to know of a source, which the catalog of a session gives it.
type Source struct {
	// Ref is the handle of the source in the session. It is not reused.
	Ref SourceRef
	// ID is the id of the source in its plugin, which orders sources that compete for a slot. It is not empty and at
	// most signals.MaxSourceIDBytes.
	ID string
	// Rank orders sources that compete for a slot, lexicographically: lower first. It has at most MaxSourceRankValues
	// values.
	Rank []int64
	// Info describes the source in the reports of the session: its kind, label and labels. The scheduler sets its ID,
	// state, reason and flags. The zero value describes a source by its id.
	Info signals.SourceInfo
	// Intro is the entry that the frame of the first line of the source introduces. Its Source is Ref. Its NewSubject
	// is the definition of its subject, which the first source of a subject gives and the others may leave nil: Add
	// keeps the definition of each subject, refuses a source of a subject that nothing defined (ErrUnknownSubject) or
	// that defines it differently (ErrSubjectConflict), and the frame of whichever source of the subject reaches one
	// first introduces it.
	Intro Introduction
	// Pending says that the source cannot be opened yet: selected, it takes no slot and counts no failure, and it is
	// pending until the source is replaced by a new instance of itself (Remove, and Add with a new Ref).
	Pending bool
	// FirstLine is a lifecycle line that is written ahead of the first line that the source delivers, with that
	// line's time, or when its stream ends if it delivers none: "restarted: ..." for a new instance. It is cleaned and
	// held to the body rule as every lifecycle line is. Empty writes none.
	FirstLine string
	// Open opens the stream of the source. A nil Open fails the source with the kind FailUnsupported.
	Open func(ctx context.Context, req StreamRequest) (io.ReadCloser, error)
	// ReplayCount says how many of the first lines of a stream that Open is about to open are replay, for a session
	// that follows. Nil gives the source no replay markers. ErrReplayUnknown leaves an opening without them.
	ReplayCount func(ctx context.Context, req StreamRequest) (int64, error)
}

type openMode uint8

const (
	openFirst openMode = iota
	openResume
	openTail
)

type actionKind uint8

const (
	// actStart is a reader to start, for the source and the generation, with the request to open.
	actStart actionKind = iota + 1
	// actStop is a reader to stop.
	actStop
	// actLine is a lifecycle line to write for the source.
	actLine
	// actState is a change of the state of a source, which the session reports.
	actState
	// actCaughtUp is a source that has delivered what it held when it opened.
	actCaughtUp
)

// action is what the engine asks its runner to do. The engine decides and the runner does: it starts a reader, stops
// one, writes a line, reports a state.
type action struct {
	kind  actionKind
	ref   SourceRef
	gen   uint64
	mode  openMode
	req   StreamRequest
	level severity.Severity
	text  string
	// owed says that a line goes ahead of the first line that the opening delivers, and not when the opening is made.
	owed bool
	// atEnd says that an owed line is written when the opening ends, if it delivered no line.
	atEnd bool
}

// node is a source as the engine holds it.
type node struct {
	src      Source
	selected bool
	pinned   bool
	state    signals.SourceState
	slot     bool
	stopping bool
	queued   bool
	removed  bool
	gen      uint64 // the reader that runs, or zero
	attempts int
	retryAt  time.Time
	openedAt time.Time
	lastTS   int64
	skipAt   int
	// delivered is the lines that the source has delivered, or, for a source that starts from a resume point, one for
	// the point.
	delivered  int
	tailNext   bool
	everOpened bool
	failClass  string
	failSeq    uint64
	pending    bool
	endedMsg   string
	// reported is true when the last state that the session reported of the source was a selected one.
	reported bool
	heapIdx  int // in the queue of the waiting, or -1
	dlIdx    int // in the heap of deadlines, or -1
}

// before reports whether n streams before o: pins first, then rank, lexicographically, then id.
func (n *node) before(o *node) bool {
	if n.pinned != o.pinned {
		return n.pinned
	}
	if c := slices.Compare(n.src.Rank, o.src.Rank); c != 0 {
		return c < 0
	}
	return n.src.ID < o.src.ID
}

// startBucket limits the openings of a session to StartBurst at once and then one every StartInterval: the generic cell
// rate algorithm, with the time at which the bucket would be empty as its only state.
type startBucket struct{ empty time.Time }

// allow spends a start if one is available.
func (b *startBucket) allow(now time.Time) bool {
	if b.empty.Before(now) {
		b.empty = now
	}
	if b.empty.Sub(now) > (StartBurst-1)*StartInterval {
		return false
	}
	b.empty = b.empty.Add(StartInterval)
	return true
}

// nextAt is when the next start is allowed.
func (b *startBucket) nextAt() time.Time {
	return b.empty.Add(-(StartBurst - 1) * StartInterval)
}

// backoff is the delay before the nth try: one second doubling to thirty, spread by the jitter, and never outside those
// two. A count below one is the first try.
func backoff(attempts int, jitter func(time.Duration) time.Duration) time.Duration {
	const maxDoublings = 5
	d := min(ReconnectInitialDelay<<min(max(attempts, 1)-1, maxDoublings), ReconnectMaxDelay)
	return min(max(jitter(d), ReconnectInitialDelay), ReconnectMaxDelay)
}

// breaker is the half-open breaker of a session: after BreakerThreshold permanent failures of one class in a row no
// waiting source is promoted, and once the breaker has been open for a backoff one waiting source is let through. A
// source that opens closes the breaker, and one that fails the same way arms the next probe.
type breaker struct {
	class     string
	run       int
	probeAt   time.Time
	probe     *node
	transient string
}

// waitHeap is the queue of the selected sources that have no slot, in the order that they stream.
type waitHeap struct{ nodes []*node }

func (h *waitHeap) Len() int           { return len(h.nodes) }
func (h *waitHeap) Less(i, j int) bool { return h.nodes[i].before(h.nodes[j]) }
func (h *waitHeap) Swap(i, j int) {
	h.nodes[i], h.nodes[j] = h.nodes[j], h.nodes[i]
	h.nodes[i].heapIdx, h.nodes[j].heapIdx = i, j
}
func (h *waitHeap) Push(x any) {
	n, ok := x.(*node)
	if !ok {
		return
	}
	n.heapIdx = len(h.nodes)
	h.nodes = append(h.nodes, n)
}

func (h *waitHeap) pop() *node {
	n, _ := heap.Pop(h).(*node)
	return n
}
func (h *waitHeap) Pop() any {
	old := h.nodes
	n := old[len(old)-1]
	old[len(old)-1] = nil
	h.nodes = old[:len(old)-1]
	n.heapIdx = -1
	return n
}

var _ heap.Interface = (*waitHeap)(nil)

// deadlineHeap holds the sources that have a retry time, earliest first, so that the next deadline is the top and a
// change of one source costs the log of their number and not a scan of all of them. compares counts the comparisons
// that the heap made, which a test reads.
type deadlineHeap struct {
	nodes    []*node
	compares int
}

func (h *deadlineHeap) Len() int { return len(h.nodes) }
func (h *deadlineHeap) Less(i, j int) bool {
	h.compares++
	return h.nodes[i].retryAt.Before(h.nodes[j].retryAt)
}
func (h *deadlineHeap) Swap(i, j int) {
	h.nodes[i], h.nodes[j] = h.nodes[j], h.nodes[i]
	h.nodes[i].dlIdx, h.nodes[j].dlIdx = i, j
}
func (h *deadlineHeap) Push(x any) {
	n, ok := x.(*node)
	if !ok {
		return
	}
	n.dlIdx = len(h.nodes)
	h.nodes = append(h.nodes, n)
}

func (h *deadlineHeap) pop() *node {
	n, _ := heap.Pop(h).(*node)
	return n
}
func (h *deadlineHeap) Pop() any {
	old := h.nodes
	n := old[len(old)-1]
	old[len(old)-1] = nil
	h.nodes = old[:len(old)-1]
	n.dlIdx = -1
	return n
}

var _ heap.Interface = (*deadlineHeap)(nil)

// The refusals of a source, in words of this package.
var (
	// ErrTooManySources is a source that a session would schedule as one more than MaxSources.
	ErrTooManySources = errors.New("logs: a session cannot schedule more sources")
	// ErrDuplicateSource is a source whose handle or id a session already schedules.
	ErrDuplicateSource = errors.New("logs: a session already schedules a source with this handle or id")
	// ErrBadSource is a source whose id, rank or entry is not valid.
	ErrBadSource = errors.New("logs: a source has an id, a rank or an entry that is not valid")
	// ErrReplayUnknown is what ReplayCount returns when the count is not known: the opening has no replay markers.
	ErrReplayUnknown = errors.New("logs: the count of replay lines is not known")
)
