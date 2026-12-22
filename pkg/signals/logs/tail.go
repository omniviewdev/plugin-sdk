package logs

import (
	"cmp"
	"container/heap"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

const (
	// tailBodyBytes bounds the bytes of the bodies of the rows that a read of rows answers: a fourth of the bytes of a
	// response, so that the frame, its tables and its columns are inside the budget that a response has.
	tailBodyBytes = signals.MaxResponseBytes / 4
	// maxTailSources bounds the sources that a read of rows reads, and tailConcurrency how many it reads at once.
	maxTailSources  = signals.DefaultSourceLimit
	tailConcurrency = StartBurst
)

// errTailDeadline is the cause that the deadline of a read gives its context.
var errTailDeadline = errors.New("logs: the deadline of the read has passed")

// tailRow is a line that a read of rows holds.
type tailRow struct {
	time    int64
	source  string
	seq     int
	subject int
	body    string
	level   severity.Severity
	// repaired says that the body rule changed the line.
	repaired bool
}

// older reports whether a is before b in the order of a read: by time, then by the id of the source, then by the
// position in the stream.
func (a *tailRow) older(b *tailRow) bool {
	return cmp.Or(cmp.Compare(a.time, b.time), cmp.Compare(a.source, b.source), cmp.Compare(a.seq, b.seq)) < 0
}

// tailHeap holds the newest rows, the oldest of them at the top.
type tailHeap []tailRow

func (h tailHeap) Len() int           { return len(h) }
func (h tailHeap) Less(i, j int) bool { return h[i].older(&h[j]) }
func (h tailHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *tailHeap) Push(x any) {
	if row, ok := x.(tailRow); ok {
		*h = append(*h, row)
	}
}
func (h *tailHeap) Pop() any {
	old := *h
	row := old[len(old)-1]
	old[len(old)-1] = tailRow{}
	*h = old[:len(old)-1]
	return row
}

// tailRead is the rows that a read holds, the newest rows that fit its limit and its bytes.
type tailRead struct {
	mu           sync.Mutex
	limit        int
	rows         tailHeap
	bytes        int
	droppedOlder bool
	since, until int64
	after        *tailRow // the cursor: only rows older than it are held
}

// wants says whether a line is one that the read still wants, before its body is copied.
func (t *tailRead) wants(time int64, source string, seq int) bool {
	if (t.since > 0 && time < t.since) || (t.until > 0 && time > t.until) {
		return false
	}
	row := tailRow{time: time, source: source, seq: seq}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.after != nil && !row.older(t.after) {
		return false
	}
	if len(t.rows) >= t.limit && !t.rows[0].older(&row) {
		t.droppedOlder = true
		return false
	}
	return true
}

// offer keeps a row, and lets go of the oldest while there are more than the limit or the bytes allow.
func (t *tailRead) offer(row tailRow) {
	t.mu.Lock()
	defer t.mu.Unlock()
	heap.Push(&t.rows, row)
	t.bytes += len(row.body)
	for len(t.rows) > t.limit || t.bytes > tailBodyBytes {
		oldest, _ := heap.Pop(&t.rows).(tailRow)
		t.bytes -= len(oldest.body)
		t.droppedOlder = true
	}
}

func encodeTailCursor(row *tailRow) string {
	b := binary.AppendVarint(nil, row.time)
	b = binary.AppendUvarint(b, uint64(len(row.source)))
	b = append(b, row.source...)
	b = binary.AppendUvarint(b, uint64(row.seq)) //nolint:gosec // seq counts lines from one.
	return base64.RawURLEncoding.EncodeToString(b)
}

// decodeTailCursor reads the cursor of a read of rows, which is the host's text: bounded, read as a time, an id and a
// position that fill it, and refused as one whole, without being repeated, when it is anything else.
func decodeTailCursor(cursor string) (*tailRow, error) {
	bad := refuseHost(signals.RuleCursor, "the cursor is not one that this read issued")
	if len(cursor) > signals.MaxCursorBytes {
		return nil, bad
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return nil, bad
	}
	at, k := binary.Varint(raw)
	if k <= 0 {
		return nil, bad
	}
	raw = raw[k:]
	n, k := binary.Uvarint(raw)
	if k <= 0 || n > signals.MaxSourceIDBytes || n > uint64(len(raw)-k) { //nolint:gosec // len(raw) is at least k.
		return nil, bad
	}
	id := string(raw[k : k+int(n)])
	raw = raw[k+int(n):]
	seq, k := binary.Uvarint(raw)
	if k <= 0 || k != len(raw) || seq > 1<<31 {
		return nil, bad
	}
	return &tailRow{time: at, source: id, seq: int(seq)}, nil
}

// tailSource is a source that a read reads.
type tailSource struct {
	subject int
	src     LogSource
	kind    Kind
	labels  []signals.Label
}

// Query answers a read of rows of a logs signal: the newest lines across the sources of the subjects, up to the limit
// of the read, in one logs frame. It reads the sources that the resolver of each subject lists and that are in the
// default rule (all of them when none is), at most maxTailSources of them, in the order of their rank and id,
// tailConcurrency at a time, and keeps no more than the limit of the read and tailBodyBytes of bodies: a line that does
// not fit is for the next page, which the cursor names. A line goes through the same rule as the line of a session. At
// the deadline of the request it answers with what it has, and the frame says that it is not all.
//
//nolint:gocognit // The checks of the request, the deadline and the reads, in the order that they happen.
func (l *Service) Query(ctx context.Context, req signals.QueryRequest) (signals.QueryResponse, error) {
	if err := req.Validate(); err != nil {
		return signals.QueryResponse{}, err
	}
	rows := req.Window.Rows
	if rows == nil {
		return signals.QueryResponse{}, signals.Unsupported(nil)
	}
	read := &tailRead{limit: rows.Limit, since: rows.Since, until: rows.Until}
	if rows.Cursor != "" {
		after, err := decodeTailCursor(rows.Cursor)
		if err != nil {
			return signals.QueryResponse{}, err
		}
		read.after = after
	}
	resources := make([]Resource, len(req.Subjects))
	for i := range req.Subjects {
		ref := req.Subjects[i].Subject.Reference
		if ref == nil {
			return signals.QueryResponse{}, signals.Unsupported(nil)
		}
		res, ok := l.resources[ref.Address.Type]
		if !ok {
			return signals.QueryResponse{}, signals.Unsupported(nil)
		}
		resources[i] = res
	}

	rctx, cancel := context.WithCancelCause(ctx)
	var running sync.WaitGroup
	var expired atomic.Bool
	l.run(&running, func() {
		select {
		case <-l.clock.After(req.Deadline):
			expired.Store(true)
			cancel(errTailDeadline)
		case <-rctx.Done():
		}
	})
	defer func() {
		cancel(nil)
		running.Wait()
	}()

	var sources []tailSource
	for i := range req.Subjects {
		listed, err := l.resolve(rctx, resources[i], req.Subjects[i], false)
		if err != nil {
			if ctx.Err() != nil {
				return signals.QueryResponse{}, context.Cause(ctx)
			}
			if expired.Load() {
				break
			}
			return signals.QueryResponse{}, err
		}
		sources = append(sources, l.tailSources(i, listed.Sources)...)
	}
	l.readAll(rctx, &running, req, sources, read)
	if ctx.Err() != nil {
		return signals.QueryResponse{}, context.Cause(ctx)
	}
	return l.tailResponse(req, sources, read, expired.Load())
}

// tailSources picks the sources that a read reads from what a resolver listed.
func (l *Service) tailSources(subject int, listed []LogSource) []tailSource {
	var picked []LogSource
	for i := range min(len(listed), maxExamined) {
		if sourceProblem(&listed[i]) == "" && listed[i].Default {
			picked = append(picked, listed[i])
		}
	}
	if len(picked) == 0 {
		for i := range min(len(listed), maxExamined) {
			if sourceProblem(&listed[i]) == "" {
				picked = append(picked, listed[i])
			}
		}
	}
	slices.SortFunc(picked, func(a, b LogSource) int {
		return cmp.Or(slices.Compare(a.Rank, b.Rank), cmp.Compare(a.ID, b.ID))
	})
	out := make([]tailSource, 0, min(len(picked), maxTailSources))
	for _, src := range picked {
		kind, ok := l.kinds[src.Kind]
		if !ok || len(out) == maxTailSources {
			continue
		}
		out = append(out, tailSource{subject: subject, src: src, kind: kind, labels: sortedLabels(src.Labels)})
	}
	return out
}

// readAll reads the sources, tailConcurrency of them at a time, until they have ended or ctx has.
func (l *Service) readAll(
	ctx context.Context, running *sync.WaitGroup, req signals.QueryRequest, sources []tailSource, read *tailRead,
) {
	slots := make(chan struct{}, tailConcurrency)
	for i := range sources {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		l.run(running, func() {
			defer func() { <-slots }()
			l.readTail(ctx, req, &sources[i], SourceRef(i+1), read) //nolint:gosec // at most maxTailSources.
		})
	}
	for range tailConcurrency {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return
		}
	}
}

// readTail reads one source to its end, and offers its lines to the read. A source that cannot be read has no lines.
func (l *Service) readTail(
	ctx context.Context, req signals.QueryRequest, s *tailSource, ref SourceRef, read *tailRead,
) {
	defer func() { _ = recover() }() // the code of a kind is the plugin's: a panic in it ends that source, and no more
	rows := req.Window.Rows
	open := OpenRequest{Ref: ref, Origin: req.Subjects[s.subject], Source: s.src, TailLines: int64(rows.Limit)}
	rc, err := s.kind.Open(ctx, open)
	if err != nil || rc == nil {
		return
	}
	seq := 0
	_ = ReadSource(ctx, rc, Options{}, func(_ context.Context, c *Chunk) error {
		for i := range c.Len() {
			row := c.Row(i)
			seq++
			if !read.wants(row.Time, s.src.ID, seq) {
				continue
			}
			read.offer(tailRow{
				time: row.Time, source: s.src.ID, seq: seq, subject: s.subject, body: c.Body(i), level: row.Severity,
				repaired: row.Repaired,
			})
		}
		return nil
	})
}

// run starts a goroutine of a read, which the read waits for before it answers.
func (l *Service) run(wg *sync.WaitGroup, fn func()) {
	wg.Add(1)
	l.scheduled.Add(1)
	go func() {
		defer wg.Done()
		defer l.scheduled.Add(-1)
		fn()
	}()
}

// tailResponse makes the answer: one logs frame of the rows that were kept, in the order that the read asked for.
//
//nolint:gocognit // The rows in order, the entries that they need, and the causes that the frame says.
func (l *Service) tailResponse(
	req signals.QueryRequest, sources []tailSource, read *tailRead, expired bool,
) (signals.QueryResponse, error) {
	kept := slices.Clone(read.rows)
	slices.SortFunc(kept, func(a, b tailRow) int {
		if a.older(&b) {
			return 1
		}
		return -1
	}) // newest first
	var cursor string
	if read.droppedOlder && len(kept) > 0 {
		cursor = encodeTailCursor(&kept[len(kept)-1])
	}
	if req.Window.Rows.Order == signals.OrderOldestFirst {
		slices.Reverse(kept)
	}
	bytes, repaired := 0, false
	for i := range kept {
		bytes += len(kept[i].body)
		repaired = repaired || kept[i].repaired
	}
	builder := signals.NewLogs(signals.LogsSpec{
		Source: signals.Source{PluginID: req.Subjects[0].PluginID, ConnectionID: req.Connection, Native: true},
		Rows:   len(kept), Bytes: bytes,
	})
	subjects := make(map[int]uint32)
	numbers := make(map[string]uint32)
	byID := make(map[string]*tailSource, len(sources))
	for i := range sources {
		byID[sources[i].src.ID] = &sources[i]
	}
	for i := range kept {
		row := &kept[i]
		n, ok := numbers[row.source]
		if !ok {
			var err error
			if n, err = introduceTail(builder, req, byID[row.source], subjects); err != nil {
				continue // a source whose entry the builder refuses is dropped alone
			}
			numbers[row.source] = n
		}
		builder.Line(signals.Line{
			Source: n, Time: row.time, Body: []byte(row.body), Severity: row.level, Origin: signals.OriginCurrent,
		})
	}
	frame, err := builder.Frame()
	if err != nil {
		return signals.QueryResponse{}, signals.TooLarge(err)
	}
	causes := slices.Clone(frame.Meta.Truncated.Causes)
	if read.droppedOlder {
		causes = append(causes, signals.CauseRows)
	}
	if repaired && !slices.Contains(causes, signals.CauseUTF8) {
		causes = append(causes, signals.CauseUTF8)
	}
	if expired {
		causes = append(causes, signals.CauseBudget)
	}
	if len(causes) != len(frame.Meta.Truncated.Causes) {
		frame.Meta.Truncated = signals.Cut(causes...)
	}
	resp := signals.QueryResponse{Frames: []signals.Frame{frame}, NextCursor: cursor}
	if err = resp.Validate(); err != nil {
		return signals.QueryResponse{}, signals.TooLarge(err)
	}
	return resp, nil
}

// introduceTail gives a source, and its subject, their numbers in the frame of a read.
func introduceTail(
	b *signals.LogsBuilder, req signals.QueryRequest, s *tailSource, subjects map[int]uint32,
) (uint32, error) {
	subject, ok := subjects[s.subject]
	if !ok {
		var err error
		q := req.Subjects[s.subject]
		if subject, err = b.AddSubject(q.PluginID, q.Subject); err != nil {
			return 0, err
		}
		subjects[s.subject] = subject
	}
	return b.AddSource(s.src.ID, subject, false, s.labels...)
}
