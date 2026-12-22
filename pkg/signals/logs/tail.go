package logs

import (
	"cmp"
	"container/heap"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

const (
	// tailBodyBytes bounds the bytes of the bodies of the rows that a read of rows answers: a fourth of the bytes of a
	// response, so that the frame, its tables and its columns are inside the budget that a response has.
	tailBodyBytes = signals.MaxResponseBytes / 4
	// maxTailSources bounds the sources that a read of rows reads in all, across its subjects, and the calls of
	// resolvers that it makes to find them: one cap for the read. tailConcurrency is how many it reads at once.
	maxTailSources  = signals.DefaultSourceLimit
	tailConcurrency = StartBurst
	// tailScanLines is how many of the last lines of each source a read asks its kind for: enough for a page of the
	// largest limit, and the window that a read looks back through. A source that gives exactly that many has older
	// lines beyond what the read can see, and the frame says that it is not all.
	tailScanLines = signals.MaxRows
	// tailReserve is the share of the deadline of a read, as one over it, that is kept for building the answer: the
	// read stops reading at the rest, before the host's context, which has the deadline of the request, ends.
	tailReserve = 8
	// cursorLead is the first byte of the cursor of a read of rows, which names its layout. The host never reads a cursor,
	// and so this is not a version of the wire.
	cursorLead = 1
)

// errTailDeadline is the cause that the deadline of a read gives its context.
var errTailDeadline = errors.New("logs: the deadline of the read has passed")

// tailRow is a line that a read of rows holds. gi is the index of its source among the sources of the read, which
// names the subject and the source, whatever their ids.
type tailRow struct {
	time     int64
	gi       int
	seq      int
	body     string
	level    severity.Severity
	repaired bool
}

// older reports whether a is before b in the order of a read: by time, then by source, then by the position in the
// stream.
func (a *tailRow) older(b *tailRow) bool {
	return cmp.Or(cmp.Compare(a.time, b.time), cmp.Compare(a.gi, b.gi), cmp.Compare(a.seq, b.seq)) < 0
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
	// incomplete says that the answer is not all of what was asked: a source failed or went on past what the read can
	// see, a bound of the read was reached, or the deadline passed.
	incomplete atomic.Bool
}

// wants says whether a line is one that the read still wants, before its body is copied.
func (t *tailRead) wants(time int64, gi, seq int) bool {
	if (t.since > 0 && time < t.since) || (t.until > 0 && time > t.until) {
		return false
	}
	row := tailRow{time: time, gi: gi, seq: seq}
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

// snapshot is the rows that the read holds, and whether older ones were left out, taken under the lock that the readers
// write under.
func (t *tailRead) snapshot() (tailHeap, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.rows), t.droppedOlder
}

// queryDigest binds a cursor to the query that issued it: the connection, the subjects, the window and the limit.
func queryDigest(req *signals.QueryRequest) [8]byte {
	h := sha256.New()
	rows := req.Window.Rows
	_, _ = h.Write([]byte(req.Connection))
	for i := range req.Subjects {
		raw, _ := json.Marshal(req.Subjects[i].Subject)
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(req.Subjects[i].PluginID))
		_, _ = h.Write(raw)
	}
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(strconv.FormatInt(rows.Since, 10) + "/" + strconv.FormatInt(rows.Until, 10) + "/" +
		strconv.Itoa(rows.Limit)))
	var out [8]byte
	copy(out[:], h.Sum(nil))
	return out
}

// encodeTailCursor names the place of a row in the order of a read, in the query that made it: a version, a digest of
// the query, and the time, the source and the position of the row. It is a few bytes, whatever the id of the source.
func encodeTailCursor(digest [8]byte, row *tailRow) string {
	b := append([]byte{cursorLead}, digest[:]...)
	b = binary.AppendVarint(b, row.time)
	b = binary.AppendUvarint(b, uint64(row.gi))  //nolint:gosec // gi counts sources from zero.
	b = binary.AppendUvarint(b, uint64(row.seq)) //nolint:gosec // seq counts lines from one.
	return base64.RawURLEncoding.EncodeToString(b)
}

// decodeTailCursor reads the cursor of a read of rows, which is the host's text: bounded, of this version, issued for
// this query, and read as a time, a source and a position that fill it. Anything else is refused as one whole, without
// being repeated.
func decodeTailCursor(cursor string, digest [8]byte) (*tailRow, error) {
	bad := refuseHost(signals.RuleCursor, "the cursor is not one that this read issued")
	if len(cursor) > signals.MaxCursorBytes {
		return nil, bad
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil || len(raw) < 1+len(digest) || raw[0] != cursorLead || [8]byte(raw[1:1+len(digest)]) != digest {
		return nil, bad
	}
	raw = raw[1+len(digest):]
	at, k := binary.Varint(raw)
	if k <= 0 {
		return nil, bad
	}
	raw = raw[k:]
	gi, k := binary.Uvarint(raw)
	if k <= 0 || gi >= maxTailSources {
		return nil, bad
	}
	raw = raw[k:]
	seq, k := binary.Uvarint(raw)
	if k <= 0 || k != len(raw) || seq > 1<<31 {
		return nil, bad
	}
	return &tailRow{time: at, gi: int(gi), seq: int(seq)}, nil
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
// default rule (all of them when none is), in the order of their rank and id, tailConcurrency at a time. maxTailSources
// is the one cap of the read: it reads at most that many sources in all, and calls at most that many resolvers to find
// them. It asks each source for its last tailScanLines lines, keeps no more than the limit of the read and
// tailBodyBytes of bodies, and a line that does not fit is for the next page, which the cursor names; the cursor is
// bound to the query that issued it. A line goes through the same rule as the line of a session. When the deadline of
// the request passes, a source fails, or a bound of the read is reached, the frame says that it is not all.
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
	digest := queryDigest(&req)
	read := &tailRead{limit: rows.Limit, since: rows.Since, until: rows.Until}
	if rows.Cursor != "" {
		after, err := decodeTailCursor(rows.Cursor, digest)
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
		case <-l.clock.After(req.Deadline - req.Deadline/tailReserve):
			expired.Store(true)
			cancel(errTailDeadline)
		case <-rctx.Done():
		}
	})
	defer func() {
		cancel(nil)
		running.Wait()
	}()

	sources, err := l.findTailSources(rctx, req, resources, read)
	if err != nil {
		if hostStopped(ctx) {
			return signals.QueryResponse{}, context.Cause(ctx)
		}
		if !expired.Load() && ctx.Err() == nil {
			return signals.QueryResponse{}, err
		}
		read.incomplete.Store(true)
	}
	if read.after != nil && read.after.gi >= len(sources) {
		return signals.QueryResponse{}, refuseHost(signals.RuleCursor, "the cursor is not one that this read issued")
	}
	l.readAll(rctx, req, sources, read) // returns when every reader has
	if hostStopped(ctx) {
		return signals.QueryResponse{}, context.Cause(ctx)
	}
	if expired.Load() || ctx.Err() != nil {
		read.incomplete.Store(true)
	}
	return l.tailResponse(req, sources, read, digest)
}

// hostStopped says that the host ended the read: its context was cancelled. The deadline of the host's own context is
// the deadline of the request, which the read answers at, with what it has, and does not take for a refusal.
func hostStopped(ctx context.Context) bool {
	return ctx.Err() != nil && !errors.Is(ctx.Err(), context.DeadlineExceeded)
}

// findTailSources asks the resolvers of the subjects, in order, for the sources to read, until the one cap of the read
// is reached.
func (l *Service) findTailSources(
	ctx context.Context, req signals.QueryRequest, resources []Resource, read *tailRead,
) ([]tailSource, error) {
	var sources []tailSource
	for i := range req.Subjects {
		if len(sources) >= maxTailSources || i >= maxTailSources {
			read.incomplete.Store(true)
			break
		}
		listed, err := l.resolve(ctx, resources[i], req.Subjects[i], false)
		if err != nil {
			return sources, err
		}
		picked, more := l.tailSources(i, listed.Sources, maxTailSources-len(sources))
		sources = append(sources, picked...)
		if more {
			read.incomplete.Store(true)
		}
	}
	return sources, nil
}

// tailSources picks the sources that a read reads, at most room of them, from what a resolver listed, and says whether
// there were more.
func (l *Service) tailSources(subject int, listed []LogSource, room int) ([]tailSource, bool) {
	if len(listed) > maxExamined {
		l.dropped.Add(int64(len(listed) - maxExamined))
	}
	var valid, picked []LogSource
	for i := range min(len(listed), maxExamined) {
		if sourceProblem(&listed[i]) != "" {
			l.dropped.Add(1)
			continue
		}
		valid = append(valid, listed[i])
		if listed[i].Default {
			picked = append(picked, listed[i])
		}
	}
	if len(picked) == 0 {
		picked = valid
	}
	slices.SortFunc(picked, func(a, b LogSource) int {
		return cmp.Or(slices.Compare(a.Rank, b.Rank), cmp.Compare(a.ID, b.ID))
	})
	out := make([]tailSource, 0, min(len(picked), room))
	more := false
	for _, src := range picked {
		kind, ok := l.kinds[src.Kind]
		if !ok {
			continue
		}
		if len(out) == room {
			more = true
			break
		}
		out = append(out, tailSource{subject: subject, src: src, kind: kind, labels: sortedLabels(src.Labels)})
	}
	return out, more
}

// readAll reads the sources, tailConcurrency of them at a time, and returns when every reader has: what it returns
// is a read that no goroutine still writes to.
func (l *Service) readAll(ctx context.Context, req signals.QueryRequest, sources []tailSource, read *tailRead) {
	var readers sync.WaitGroup
	defer readers.Wait()
	slots := make(chan struct{}, tailConcurrency)
	for i := range sources {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		l.run(&readers, func() {
			defer func() { <-slots }()
			l.readTail(ctx, req, &sources[i], i, read)
		})
	}
}

// readTail reads one source to its end, and offers its lines to the read. A source that cannot be read, or that fails
// on the way, makes the answer incomplete.
func (l *Service) readTail(ctx context.Context, req signals.QueryRequest, s *tailSource, gi int, read *tailRead) {
	defer func() {
		if recover() != nil { // the code of a kind is the plugin's: a panic in it ends that source, and no more
			read.incomplete.Store(true)
		}
	}()
	rows := req.Window.Rows
	ref := SourceRef(gi + 1) //nolint:gosec // gi is below maxTailSources.
	open := OpenRequest{
		Ref: ref, Origin: req.Subjects[s.subject], Source: s.src, TailLines: tailScanLines,
	}
	if rows.Since > 0 {
		since := timeOfMicros(rows.Since)
		open.SinceTime = &since
	}
	rc, err := s.kind.Open(ctx, open)
	if err != nil || rc == nil {
		read.incomplete.Store(true)
		return
	}
	seq := 0
	err = ReadSource(ctx, rc, Options{}, func(_ context.Context, c *Chunk) error {
		for i := range c.Len() {
			row := c.Row(i)
			seq++
			if !read.wants(row.Time, gi, seq) {
				continue
			}
			read.offer(tailRow{
				time: row.Time, gi: gi, seq: seq, body: c.Body(i), level: row.Severity, repaired: row.Repaired,
			})
		}
		return nil
	})
	if (err != nil && ctx.Err() == nil) || seq == tailScanLines {
		// The stream failed, or it gave exactly the lines that were asked for and has older ones beyond them.
		read.incomplete.Store(true)
	}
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
func (l *Service) tailResponse(
	req signals.QueryRequest, sources []tailSource, read *tailRead, digest [8]byte,
) (signals.QueryResponse, error) {
	kept, droppedOlder := read.snapshot()
	slices.SortFunc(kept, func(a, b tailRow) int {
		if a.older(&b) {
			return 1
		}
		return -1
	}) // newest first
	var cursor string
	if droppedOlder && len(kept) > 0 {
		cursor = encodeTailCursor(digest, &kept[len(kept)-1])
	}
	if req.Window.Rows.Order == signals.OrderOldestFirst {
		slices.Reverse(kept)
	}
	frame, err := tailFrame(req, sources, kept)
	if err != nil {
		return signals.QueryResponse{}, signals.TooLarge(err)
	}
	causes := slices.Clone(frame.Meta.Truncated.Causes)
	for _, c := range []struct {
		when  bool
		cause signals.Cause
	}{
		{droppedOlder, signals.CauseRows},
		{read.incomplete.Load(), signals.CauseBudget},
	} {
		if c.when && !slices.Contains(causes, c.cause) {
			causes = append(causes, c.cause)
		}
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

// tailFrame makes the logs frame of the rows. Each source, and each subject, has an entry of its own, whatever the ids:
// two subjects may both list a source with the id of another's.
func tailFrame(req signals.QueryRequest, sources []tailSource, kept []tailRow) (signals.Frame, error) {
	bytes, repaired := 0, false
	for i := range kept {
		bytes += len(kept[i].body)
		repaired = repaired || kept[i].repaired
	}
	b := signals.NewLogs(signals.LogsSpec{
		Source: signals.Source{PluginID: req.Subjects[0].PluginID, ConnectionID: req.Connection, Native: true},
		Rows:   len(kept), Bytes: bytes,
	})
	subjects := make(map[int]uint32)
	numbers := make(map[int]uint32)
	for i := range kept {
		row := &kept[i]
		n, ok := numbers[row.gi]
		if !ok {
			var err error
			if n, err = introduceTail(b, req, &sources[row.gi], subjects); err != nil {
				continue // a source whose entry the builder refuses is dropped alone
			}
			numbers[row.gi] = n
		}
		b.Line(signals.Line{
			Source: n, Time: row.time, Body: []byte(row.body), Severity: row.level, Origin: signals.OriginCurrent,
		})
	}
	frame, err := b.Frame()
	if err != nil {
		return signals.Frame{}, err
	}
	if repaired && !slices.Contains(frame.Meta.Truncated.Causes, signals.CauseUTF8) {
		frame.Meta.Truncated = signals.Cut(append(slices.Clone(frame.Meta.Truncated.Causes), signals.CauseUTF8)...)
	}
	return frame, nil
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
