package audit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"slices"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

// Position describes the exact position after an offered row. A zero value
// is invalid: call Resume, Unresumable, or End explicitly.
type Position struct {
	kind   positionKind
	cursor []byte
}

type positionKind uint8

const (
	resume positionKind = iota + 1
	unresumable
	end
)

// Resume offers a cursor after this row. The writer copies it only on acceptance.
func Resume(after []byte) Position { return Position{kind: resume, cursor: after} }

// Unresumable permits a nonfinal row from a provider that cannot resume. If a
// page cap stops this read, the writer returns a budget gap, never a cursor.
func Unresumable() Position { return Position{kind: unresumable} }

// End marks a known final row. Use Finish if EOF is learned after the last row.
func End() Position { return Position{kind: end} }

// PageWriter belongs to one synchronous Query. Stop reading as soon as Add or
// AdvanceEmpty returns false. Accepted input can be reused after either call.
type PageWriter struct {
	ctx        context.Context
	request    *QueryRequest
	page       *Page
	base       int // Frozen envelope, excluding rows and optional continuation.
	gapBase    int
	rowBytes   int
	emptyMoves [][sha256.Size]byte
	budget     int
	kind       positionKind
	stopped    bool
	finished   bool
	err        error
}

// Begin fixes the source snapshot and independent coverage before any row is
// accepted. A continuation must return the same snapshot. This method copies
// coverage on success, so the provider need not retain it.
func (w *PageWriter) Begin(snapshotID string, c *Coverage) error {
	if w.err != nil {
		return w.err
	}
	if w.page != nil || !identifier(snapshotID) || !coverage(w.request.Window, c) || !knownFields(c.ProtoReflect()) {
		w.err = ErrInvalidEvidence
		return w.err
	}
	r := w.request
	if r.SnapshotId != "" && r.SnapshotId != snapshotID {
		w.err = ErrResetRequired
		return w.err
	}
	w.page = &Page{SourceId: r.SourceId, ProfileId: r.ProfileId, ProfileRevision: r.ProfileRevision,
		SnapshotId: snapshotID, Coverage: proto.CloneOf(c)}
	w.base = proto.Size(w.page)
	if w.base > w.budget {
		w.err = ErrResourceLimit
	}
	return w.err
}

// Add validates and sizes one offered row and its position atomically.
func (w *PageWriter) Add(row *Evidence, position Position) bool {
	if !w.open() {
		return false
	}
	if len(w.page.Rows) == int(w.request.Limit) {
		w.stopAtCap()
		return false
	}
	if !w.validPosition(position) {
		return false
	}
	var previous *Evidence
	if n := len(w.page.Rows); n != 0 {
		previous = w.page.Rows[n-1]
	}
	if !evidence(w.request, row, previous) || !knownFields(row.ProtoReflect()) {
		w.err = ErrInvalidEvidence
		return false
	}
	for _, accepted := range w.page.Rows {
		if accepted.Key == row.Key {
			w.err = ErrInvalidEvidence
			return false
		}
	}
	size := encodedBytes(5, proto.Size(row))
	envelope := w.base
	if position.kind == unresumable {
		// Reserve space for a conservative gap if the next row does not fit.
		if w.gapBase == 0 {
			w.gapBase = w.budgetEnvelope()
		}
		envelope = max(envelope, w.gapBase)
	}
	if envelope+w.rowBytes+size+cursorBytes(position.cursor) > w.budget {
		w.stopAtCap()
		return false
	}
	w.page.Rows = append(w.page.Rows, proto.CloneOf(row))
	w.rowBytes += size
	w.acceptPosition(position)
	return true
}

// AdvanceEmpty records progress without accepting a row. It is not EOF. It
// may also follow accepted rows if they are still represented by the new point.
// At most 32 empty advances fit in one call; the last accepted point survives.
func (w *PageWriter) AdvanceEmpty(after []byte) bool {
	if !w.open() {
		return false
	}
	position := Resume(after)
	if !w.validPosition(position) {
		return false
	}
	if len(w.emptyMoves) == 32 {
		w.stopped = true
		return false
	}
	digest := sha256.Sum256(after)
	if slices.Contains(w.emptyMoves, digest) {
		w.err = ErrInvalidEvidence
		return false
	}
	if w.base+w.rowBytes+cursorBytes(after) > w.budget {
		w.stopAtCap()
		return false
	}
	w.emptyMoves = append(w.emptyMoves, digest)
	w.acceptPosition(position)
	return true
}

// Finish marks observed EOF and clears the continuation. It cannot hide a cap
// or a validation error. It also permits a valid, exhausted zero-row reply.
func (w *PageWriter) Finish() {
	if w.open() {
		w.acceptPosition(End())
	}
}

func (w *PageWriter) open() bool {
	if w.err != nil || w.stopped || w.finished {
		return false
	}
	if w.page == nil {
		w.err = ErrInvalidEvidence
		return false
	}
	if err := w.ctx.Err(); err != nil {
		w.err = err
		return false
	}
	return true
}

func (w *PageWriter) validPosition(p Position) bool {
	if p.kind == end {
		return true
	}
	if p.kind != resume && p.kind != unresumable || w.kind != 0 && p.kind != w.kind {
		w.err = ErrInvalidEvidence
		return false
	}
	if p.kind == resume {
		if len(p.cursor) > MaxCursorBytes {
			w.err = ErrResourceLimit
			return false
		}
		if len(p.cursor) == 0 || bytes.Equal(p.cursor, w.request.Continuation) || bytes.Equal(p.cursor, w.page.Continuation) {
			w.err = ErrInvalidEvidence
			return false
		}
	}
	return true
}

func (w *PageWriter) acceptPosition(p Position) {
	w.kind = p.kind
	w.finished = p.kind == end
	if w.finished {
		w.page.Continuation = nil
	} else {
		w.page.Continuation = append(w.page.Continuation[:0], p.cursor...)
	}
}

func (w *PageWriter) stopAtCap() {
	w.stopped = true
	if len(w.page.Rows) == 0 {
		// Empty native progress cannot make an unrepresentable first match
		// resumable; that would let the next page fail on the same row.
		w.err = ErrResourceLimit
	} else if w.kind == unresumable {
		w.page.Coverage = budgetCoverage(w.page.Coverage.Requested)
	}
}

func (w *PageWriter) budgetEnvelope() int {
	requested := proto.Size(w.page.Coverage.Requested)
	gap := encodedBytes(1, requested) + protowire.SizeTag(2) + protowire.SizeVarint(uint64(GapReason_QUERY_BUDGET))
	limitedCoverage := encodedBytes(1, requested) + encodedBytes(3, gap)
	return w.base - encodedBytes(7, proto.Size(w.page.Coverage)) + encodedBytes(7, limitedCoverage)
}

func budgetCoverage(requested *Window) *Coverage {
	return &Coverage{Requested: requested, Gaps: []*Gap{{Window: requested, Reason: GapReason_QUERY_BUDGET}}}
}

func (w *PageWriter) result() (*Page, error) {
	if w.err != nil {
		return nil, w.err
	}
	if w.page == nil || !w.finished && !w.stopped && len(w.page.Continuation) == 0 {
		return nil, ErrInvalidEvidence
	}
	return w.page, nil
}

func cursorBytes(cursor []byte) int {
	if len(cursor) == 0 {
		return 0
	}
	return encodedBytes(6, len(cursor))
}

func encodedBytes(field protowire.Number, size int) int {
	return protowire.SizeTag(field) + protowire.SizeBytes(size)
}
