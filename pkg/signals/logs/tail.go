package logs

import (
	"bytes"
	"cmp"
	"container/heap"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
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
	// keyBytes is the size of the digest that names a query and the digest that names a source, and tagBytes the size of
	// the digest that holds a cursor together.
	keyBytes = 16
	tagBytes = 8
)

// digest is the name of a query, or of a source in a read, which are the first bytes of a SHA-256.
type digest [keyBytes]byte

// errTailDeadline is the cause that the deadline of a read gives its context.
var errTailDeadline = errors.New("logs: the deadline of the read has passed")

// tailRow is a line that a read of rows holds. key names its source by its subject and its id, and gi is the index of
// the source among the sources of this read, which the frame numbers it by.
type tailRow struct {
	time     int64
	key      digest
	gi       int
	seq      int
	body     string
	level    severity.Severity
	repaired bool
}

// older reports whether a is before b in the order of a read: by time, then by source, then by the position in the
// stream. The order does not depend on where a source is in a list: a source is named by its subject and its id.
func (a *tailRow) older(b *tailRow) bool {
	return cmp.Or(cmp.Compare(a.time, b.time), bytes.Compare(a.key[:], b.key[:]), cmp.Compare(a.seq, b.seq)) < 0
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
	// evicted is the newest row that was let go for the limit or the bytes. A row that is not newer than it is for a
	// later page, and is not held: the cursor of a page is its oldest row, and a row that was left out and is older than
	// that would be skipped.
	evicted *tailRow
	// incomplete says that the answer is not all of what was asked: a source failed or went on past what the read can
	// see, a bound of the read was reached, or the deadline passed.
	incomplete atomic.Bool
	// denied counts the sources that refused to be read.
	denied atomic.Int64
}

// failed records a source that could not be read, or that failed on the way.
func (r *tailRead) failed(err error) {
	r.incomplete.Store(true)
	if signals.ProviderErrorKindOf(err) == signals.FailDenied {
		r.denied.Add(1)
	}
}

// wants says whether a line is one that the read still wants, before its body is copied.
func (t *tailRead) wants(time int64, key digest, seq int) bool {
	if (t.since > 0 && time < t.since) || (t.until > 0 && time > t.until) {
		return false
	}
	row := tailRow{time: time, key: key, seq: seq}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.fits(&row)
}

// fits says whether a row is one that the read holds now, and notes that older ones were left out when it is not
// because of the limit or the bytes. It is called with the lock.
func (t *tailRead) fits(row *tailRow) bool {
	if t.after != nil && !row.older(t.after) {
		return false
	}
	if t.evicted != nil && !t.evicted.older(row) {
		t.droppedOlder = true
		return false
	}
	if len(t.rows) >= t.limit && !t.rows[0].older(row) {
		t.droppedOlder = true
		return false
	}
	return true
}

// offer keeps a row, and lets go of the oldest while there are more than the limit or the bytes allow. A row that
// another reader has made too old to be held, since wants said that it was, is not kept.
func (t *tailRead) offer(row tailRow) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.fits(&row) {
		return
	}
	heap.Push(&t.rows, row)
	t.bytes += len(row.body)
	for len(t.rows) > t.limit || t.bytes > tailBodyBytes {
		oldest, _ := heap.Pop(&t.rows).(tailRow)
		t.bytes -= len(oldest.body)
		t.droppedOlder = true
		if t.evicted == nil || t.evicted.older(&oldest) {
			oldest.body = "" // only its place in the order is kept
			t.evicted = &oldest
		}
	}
}

// snapshot is the rows that the read holds, and whether older ones were left out, taken under the lock that the readers
// write under.
func (t *tailRead) snapshot() (tailHeap, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.rows), t.droppedOlder
}

// queryDigest names a query, for the cursors that it issues: everything that the query asks, and the answer of a
// cursor depends on, that is the connection, each subject, the signals, the order, the window and the limit. The
// cursor of one query is of no other. A query that selects its sources says so after the rest.
func queryDigest(req *signals.QueryRequest) digest {
	h := sha256.New()
	rows := req.Window.Rows
	writeText(h, req.Connection)
	for i := range req.Subjects {
		raw, _ := json.Marshal(req.Subjects[i].Subject)
		writeText(h, req.Subjects[i].PluginID)
		writeText(h, string(raw))
	}
	writeText(h, "signals")
	for _, id := range req.Signals {
		writeText(h, id)
	}
	writeText(h, string(rows.Order))
	writeText(h, strconv.FormatInt(rows.Since, 10)+"/"+strconv.FormatInt(rows.Until, 10)+"/"+strconv.Itoa(rows.Limit))
	if rows.Selection != nil {
		writeText(h, fmt.Sprintf("%#v", *rows.Selection)) // it holds no map and no pointer, and quotes every text
	}
	var out digest
	copy(out[:], h.Sum(nil))
	return out
}

// writeText writes a text to a hash with its length, so that two lists of texts that join to one text are two inputs.
func writeText(h interface{ Write([]byte) (int, error) }, text string) {
	_, _ = h.Write(binary.AppendUvarint(nil, uint64(len(text))))
	_, _ = h.Write([]byte(text))
}

// sourceKey names a source of a read by its subject and its id, and by nothing of where it is in a list.
func sourceKey(subject *signals.QuerySubject, id string) digest {
	h := sha256.New()
	raw, _ := json.Marshal(subject.Subject)
	writeText(h, subject.PluginID)
	writeText(h, string(raw))
	writeText(h, id)
	var out digest
	copy(out[:], h.Sum(nil))
	return out
}

// cursorTag holds the parts of a cursor together: a byte of it that is changed does not match.
func cursorTag(body []byte) []byte {
	sum := sha256.Sum256(body)
	return sum[:tagBytes]
}

// encodeTailCursor names the place of a row in the order of a read, in the query that made it: a lead, the digest of
// the query, the time of the row, the digest of its source, its position, and the tag that holds them together. It is
// a few bytes, whatever the id of the source.
func encodeTailCursor(query digest, row *tailRow) string {
	b := append([]byte{cursorLead}, query[:]...)
	b = binary.AppendVarint(b, row.time)
	b = append(b, row.key[:]...)
	b = binary.AppendUvarint(b, uint64(row.seq)) //nolint:gosec // seq counts lines from one.
	b = append(b, cursorTag(b)...)
	return base64.RawURLEncoding.EncodeToString(b)
}

// decodeTailCursor reads the cursor of a read of rows, which is the host's text: bounded, of this layout, issued for
// this query, held together by its tag, and read as a time, a source and a position that fill it. Anything else is
// refused as one whole, without being repeated. The tag keeps a cursor that was changed, or cut, from naming another
// place: it is the integrity of the pages of a read, and it authorizes nothing, since a read reads only the sources
// that the resolvers listed, whatever a cursor says.
func decodeTailCursor(cursor string, query digest) (*tailRow, error) {
	bad := refuseHost(signals.RuleCursor, "the cursor is not one that this read issued")
	if len(cursor) > signals.MaxCursorBytes {
		return nil, bad
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil || len(raw) < 1+keyBytes+tagBytes || raw[0] != cursorLead {
		return nil, bad
	}
	body, tag := raw[:len(raw)-tagBytes], raw[len(raw)-tagBytes:]
	if !bytes.Equal(tag, cursorTag(body)) || !bytes.Equal(body[1:1+keyBytes], query[:]) {
		return nil, bad
	}
	body = body[1+keyBytes:]
	at, k := binary.Varint(body)
	if k <= 0 || len(body) < k+keyBytes {
		return nil, bad
	}
	row := &tailRow{time: at}
	copy(row.key[:], body[k:k+keyBytes])
	seq, k2 := binary.Uvarint(body[k+keyBytes:])
	if k2 <= 0 || k+keyBytes+k2 != len(body) || seq > 1<<31 {
		return nil, bad
	}
	row.seq = int(seq)
	return row, nil
}

// tailSource is a source that a read reads. key names it by its subject and its id.
type tailSource struct {
	subject int
	src     LogSource
	kind    Kind
	labels  []signals.Label
	key     digest
}

// Query answers a read of rows of a logs signal: the newest lines across the sources of the subjects, up to the limit
// of the read, in one logs frame. It reads the sources that the resolver of each subject lists and that the selection
// of the read covers, or without one those in the default rule (all of them when none is), in the order of their rank
// and id, tailConcurrency at a time. maxTailSources is the one cap of the read, which the limit of a selection lowers:
// it reads at most that many sources in all, and calls at most that many resolvers to find them. It asks each source
// for its last tailScanLines lines, keeps no more than the limit of the read and tailBodyBytes of bodies, and a line
// that does not fit is for the next page, which the cursor names; the cursor is bound to the query that issued it. A
// line goes through the same rule as the line of a session. When the deadline of the request passes, a source fails, or
// a bound of the read is reached, the frame says that it is not all.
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
	query := queryDigest(&req)
	read := &tailRead{limit: rows.Limit, since: rows.Since, until: rows.Until}
	if rows.Cursor != "" {
		after, err := decodeTailCursor(rows.Cursor, query)
		if err != nil {
			return signals.QueryResponse{}, err
		}
		read.after = after
	}
	var selected *matcher
	if rows.Selection != nil {
		var err error
		if selected, err = compileSelection(*rows.Selection); err != nil {
			return signals.QueryResponse{}, err
		}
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

	sources, err := l.findTailSources(rctx, req, resources, selected, read)
	if err != nil {
		if hostStopped(ctx) {
			return signals.QueryResponse{}, context.Cause(ctx)
		}
		if !expired.Load() && ctx.Err() == nil {
			return signals.QueryResponse{}, err
		}
		read.incomplete.Store(true)
	}
	if read.after != nil && !slices.ContainsFunc(sources, func(s tailSource) bool { return s.key == read.after.key }) {
		// the cursor names a source that this read does not have: it is not a place in this read
		return signals.QueryResponse{}, refuseHost(signals.RuleCursor, "the cursor is not one that this read issued")
	}
	l.readAll(rctx, req, sources, read) // returns when every reader has
	if hostStopped(ctx) {
		return signals.QueryResponse{}, context.Cause(ctx)
	}
	if expired.Load() || ctx.Err() != nil {
		read.incomplete.Store(true)
	}
	return l.tailResponse(req, sources, read, query)
}

// hostStopped says that the host ended the read: its context was cancelled. The deadline of the host's own context is
// the deadline of the request, which the read answers at, with what it has, and does not take for a refusal.
func hostStopped(ctx context.Context) bool {
	return ctx.Err() != nil && !errors.Is(ctx.Err(), context.DeadlineExceeded)
}

// findTailSources asks the resolvers of the subjects, in order, for the sources to read, until the one cap of the read
// is reached.
func (l *Service) findTailSources(
	ctx context.Context, req signals.QueryRequest, resources []Resource, selected *matcher, read *tailRead,
) ([]tailSource, error) {
	room := maxTailSources
	if selected != nil {
		room = req.Window.Rows.Selection.AppliedLimit(maxTailSources, maxTailSources)
	}
	var sources []tailSource
	for i := range req.Subjects {
		if len(sources) >= room || i >= maxTailSources {
			read.incomplete.Store(true)
			break
		}
		listed, err := l.resolve(ctx, resources[i], req.Subjects[i], false)
		if err != nil {
			return sources, err
		}
		picked, more := l.tailSources(i, &req.Subjects[i], listed.Sources, selected, room-len(sources))
		sources = append(sources, picked...)
		if more {
			read.incomplete.Store(true)
		}
	}
	return sources, nil
}

// tailSources picks the sources that a read reads, at most room of them, from what a resolver listed, and says whether
// there were more.
func (l *Service) tailSources(
	subject int, origin *signals.QuerySubject, listed []LogSource, selected *matcher, room int,
) ([]tailSource, bool) {
	if len(listed) > maxExamined {
		l.dropped.Add(int64(len(listed) - maxExamined))
	}
	var valid, picked []LogSource
	seen := make(map[string]struct{})
	for i := range min(len(listed), maxExamined) {
		if _, twice := seen[listed[i].ID]; twice || sourceProblem(&listed[i]) != "" {
			l.dropped.Add(1) // an id that a subject lists twice names no one source
			continue
		}
		seen[listed[i].ID] = struct{}{}
		if selected != nil {
			if selected.selected(newEntry(listed[i])) {
				picked = append(picked, listed[i])
			}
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
		out = append(out, tailSource{
			subject: subject, src: src, kind: kind, labels: sortedLabels(src.Labels), key: sourceKey(origin, src.ID),
		})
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
		read.failed(err)
		return
	}
	seq := 0
	err = ReadSource(ctx, rc, Options{}, func(_ context.Context, c *Chunk) error {
		for i := range c.Len() {
			row := c.Row(i)
			seq++
			if !read.wants(row.Time, s.key, seq) {
				continue
			}
			read.offer(tailRow{
				time: row.Time, key: s.key, gi: gi, seq: seq, body: c.Body(i), level: row.Severity, repaired: row.Repaired,
			})
		}
		return nil
	})
	switch {
	case err != nil && ctx.Err() == nil:
		read.failed(err)
	case seq == tailScanLines:
		// It gave exactly the lines that were asked for and has older ones beyond them.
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
	req signals.QueryRequest, sources []tailSource, read *tailRead, query digest,
) (signals.QueryResponse, error) {
	kept, droppedOlder := read.snapshot()
	// A read that no source allows was denied, and was not cut short.
	if len(kept) == 0 && len(sources) > 0 && read.denied.Load() == int64(len(sources)) {
		return signals.QueryResponse{}, signals.Denied(nil)
	}
	slices.SortFunc(kept, func(a, b tailRow) int {
		if a.older(&b) {
			return 1
		}
		return -1
	}) // newest first
	var cursor string
	if droppedOlder && len(kept) > 0 {
		cursor = encodeTailCursor(query, &kept[len(kept)-1])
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
