package logs

import (
	"context"
	"errors"
	"io"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
)

// ErrResumeCut is what ReadSource returns when its filter cut the read: the stream of a resume did not reach the point
// where the source stopped within the bounds of a resume.
var ErrResumeCut = errors.New("resume cut")

// Deliver takes the lines that a reader read, in the order that it read them. The chunk is the receiver's: nothing else
// holds it. A receiver that has no room for it waits, and that is how a host that stops reading stops the reader: it
// waits for the flow credit of the chunk, and the context that it is given ends when the read does, so that the wait
// does too. An error from Deliver ends the read, and the read returns it. A receiver that fails owns the credit of the
// chunk that it failed on, which the reader does not hand out again.
type Deliver func(ctx context.Context, c *Chunk) error

// Options are what a read can be given. The zero value reads a stream whose every line is kept.
type Options struct {
	// Filter decides what to do with each line, or piece, before it is read into a chunk: keep it, drop it, or cut the
	// read. A line that is kept after fewer lines at a resume point than were delivered there means the stream started
	// after the point, and gap says so. Nil keeps every line. It is the skipper of a resumed stream.
	Filter func(ts int64, size int) (keep, gap, cut bool)
	// Replay is called for each line that is kept, and says whether it is one of the lines that the source already held
	// when its stream opened, and whether it is the last of them. Nil says neither.
	Replay func() (replay, last bool)

	// detect reads the severity of a line, and is severity.Detect unless a test says another.
	detect func([]byte) severity.Severity
	// sizes are the bounds, which are the constants of this package unless a test makes them small.
	sizes sizes
}

// ReadSource reads a log source's stream to its end, or its first error, and hands the lines over in chunks. It closes
// the stream, and has returned before anything that it started has: when the context ends, or the receiver fails, the
// stream is closed, which ends a read that is blocked, and ReadSource waits for that close before it returns. It starts
// no goroutine that outlives it, holds no timer, and a stream that has nothing to read holds none of its memory.
//
// Each line is read once. Its timestamp is split off, its severity is detected once from what is left (the head of a
// long line only: a continuation piece has none), and its body is copied into the slab of the chunk under the body rule
// (text.go). Lines are handed over when a chunk holds a hundred of them or 256 KiB, and before every read that the
// scanner needs the stream for, so that a quiet stream is not held back by lines that are waiting for company. A
// receiver that cannot take a chunk stops the reader here and nowhere else.
//
// The result is nil at the end of the stream, an EndedError when the stream ended with a reason, ErrResumeCut when the
// filter cut the read, the error of the receiver, the cause of the context when it ended the read, or the error of the
// stream. A panic of the stream's Read is not recovered here: the caller that owns the goroutine does that. A panic of
// its Close is, because Close may run on a goroutine that no caller owns.
func ReadSource(ctx context.Context, rc io.ReadCloser, opts Options, deliver Deliver) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	// Closing the stream interrupts a blocked read when the read is stopped.
	closed := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(closed)
		closeSafely(rc)
	})
	defer func() {
		if !stop() {
			<-closed
		} else {
			closeSafely(rc)
		}
	}()

	rd := newReader(ctx, cancel, opts, deliver)
	err := scanLines(rc, rd.sizes, func() { rd.flush() }, rd.piece)
	if rd.stopErr == nil && ctx.Err() == nil {
		rd.flush()
	}
	switch {
	case rd.stopErr != nil:
		return rd.stopErr
	case ctx.Err() != nil:
		return context.Cause(ctx)
	}
	return err
}

// closeSafely closes a stream. A panic in the plugin's Close is not allowed to end the process: the stream is closed
// as far
// as the SDK can tell.
func closeSafely(rc io.Closer) {
	defer func() { _ = recover() }()
	_ = rc.Close()
}

// reader is the state of one read.
type reader struct {
	ctx     context.Context
	cancel  context.CancelCauseFunc
	opts    Options
	deliver Deliver
	sizes   sizes
	detect  func([]byte) severity.Severity

	rows   []Row
	slab   []byte
	credit int64
	// hintRows and hintBytes size the next chunk like the last one, so that a chunk is made with its rows and its slab
	// once, at the size that the stream gives, and not grown line by line.
	hintRows, hintBytes int
	stopErr             error
}

const (
	minHintRows  = 8
	minHintBytes = 1 << 10
)

func newReader(ctx context.Context, cancel context.CancelCauseFunc, opts Options, deliver Deliver) *reader {
	rd := &reader{
		ctx: ctx, cancel: cancel, opts: opts, deliver: deliver, sizes: opts.sizes, detect: opts.detect,
		hintRows: minHintRows, hintBytes: minHintBytes,
	}
	if rd.sizes == (sizes{}) {
		rd.sizes = defaultSizes()
	}
	if rd.detect == nil {
		rd.detect = severity.Detect
	}
	return rd
}

// fail ends the read with the error, which the first of them wins, and stops the stream.
func (rd *reader) fail(err error) {
	if rd.stopErr == nil {
		rd.stopErr = err
		rd.cancel(err)
	}
}

// flush hands over the chunk that is being made, if there is one.
func (rd *reader) flush() bool {
	if len(rd.rows) == 0 {
		return true
	}
	if rd.stopErr != nil {
		return false
	}
	chunk := &Chunk{Slab: rd.slab, Rows: rd.rows, Credit: rd.credit}
	rd.hintRows = min(max(len(rd.rows), minHintRows), rd.sizes.chunkRows)
	rd.hintBytes = min(max(len(rd.slab), minHintBytes), rd.sizes.chunkBytes)
	rd.rows, rd.slab, rd.credit = nil, nil, 0
	if err := rd.deliver(rd.ctx, chunk); err != nil {
		rd.fail(err)
		return false
	}
	return true
}

// piece reads one line, or piece of a long line, into the chunk, and stops the scan when the read is over.
func (rd *reader) piece(p piece) bool {
	if rd.stopErr != nil {
		return false
	}
	if rd.ctx.Err() != nil {
		rd.fail(context.Cause(rd.ctx))
		return false
	}
	var gap bool
	if filter := rd.opts.Filter; filter != nil {
		keep, g, cut := filter(p.ts, len(p.content))
		if cut {
			rd.fail(ErrResumeCut)
			return false
		}
		if !keep {
			return true
		}
		gap = g
	}
	var replay, last bool
	if take := rd.opts.Replay; take != nil {
		replay, last = take()
	}
	var level severity.Severity
	if p.head {
		level = rd.detect(p.content)
	}
	return rd.add(p, level, replay, last, gap)
}

// add copies the body of a line into the slab, under the body rule, as a row or as the rows that a body longer than the
// limit of a body is cut into, between characters, and hands the chunk over when it is full.
func (rd *reader) add(p piece, level severity.Severity, replay, last, gap bool) bool {
	if rd.rows == nil {
		rd.rows = make([]Row, 0, rd.hintRows)
		rd.slab = make([]byte, 0, rd.hintBytes)
	}
	start := len(rd.slab)
	var repaired bool
	rd.slab, repaired = appendBody(rd.slab, p.content)
	total := len(rd.slab) - start
	for off, first := 0, true; ; first = false {
		n := total - off
		if n > rd.sizes.body {
			n = splitBody(rd.slab[start+off:], rd.sizes.body)
		}
		row := Row{Off: start + off, Len: n, Replay: replay, Repaired: repaired}
		if first {
			row.Time, row.Severity, row.Gap = p.ts, level, gap
		}
		off += n
		if off >= total {
			row.Last = last
		}
		rd.rows = append(rd.rows, row)
		rd.credit += LineCredit(n)
		if off >= total {
			break
		}
	}
	if len(rd.rows) >= rd.sizes.chunkRows || len(rd.slab) >= rd.sizes.chunkBytes {
		return rd.flush()
	}
	return true
}
