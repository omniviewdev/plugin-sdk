package logs

import (
	"context"
	"errors"
	"io"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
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
	// Filter decides what to do with each line before it is read into a chunk: keep it, drop it, or cut the read. It is
	// asked once of a line, with the time and the size of the head of the line, and a long line is kept or dropped whole.
	// A line that is kept after fewer lines at a resume point than were delivered there means the stream started after
	// the point, and gap says so. Nil keeps every line. It is the skipper of a resumed stream.
	Filter func(ts int64, size int) (keep, gap, cut bool)
	// Replay is called once for each line that is kept, and says whether it is one of the lines that the source already
	// held when its stream opened, and whether it is the last of them. Every row of a long line has the answer, and
	// only the last row of the line says last. Nil says neither.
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

	// dropLine is true while the pieces of a line that the filter dropped go by, and lineReplay and lineLast are what
	// the replay said of the line that is being read: a line has one of each, and every piece of it has them.
	dropLine, lineReplay, lineLast bool
	// skipped is how much of the line that is being dropped has been read.
	skipped int
}

const (
	minHintRows  = 8
	minHintBytes = 1 << 10
	// growth is how much a slab that is too small grows by, up to the size of a chunk.
	growth = 2
	// expansion is the most that a byte becomes under the body rule: U+FFFD is three bytes.
	expansion = 3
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
	chunk := &Chunk{slab: rd.slab, rows: rd.rows, credit: rd.credit}
	rd.hintRows = min(max(len(rd.rows), minHintRows), rd.sizes.chunkRows)
	rd.hintBytes = min(max(len(rd.slab), minHintBytes), rd.sizes.chunkBytes)
	rd.rows, rd.slab, rd.credit = nil, nil, 0
	if err := rd.deliver(rd.ctx, chunk); err != nil {
		rd.fail(err)
		return false
	}
	return true
}

// piece reads one line, or piece of a long line, into the chunk, and stops the scan when the read is over. A line is
// asked of the filter and of the replay once, at its head: it is kept or dropped whole, and every piece of it is, or
// is not, a line that the source already held.
func (rd *reader) piece(p piece) bool {
	if rd.stopErr != nil {
		return false
	}
	if rd.ctx.Err() != nil {
		rd.fail(context.Cause(rd.ctx))
		return false
	}
	var gap bool
	var level severity.Severity
	if p.head {
		var ok bool
		if gap, ok = rd.beginLine(p); !ok {
			return rd.stopErr == nil
		}
		level = rd.detect(p.content)
	} else if rd.dropLine {
		return rd.skip(p)
	}
	return rd.add(p, level, gap)
}

// skip reads a piece after the head of a line that was dropped. The line is dropped whole, and every piece of it is
// asked of the filter, so that what it counts of the bytes that a resume skips is all of them, and none is read past
// the bound of a line: a line that takes more than that to skip cuts the read, whatever the filter says.
func (rd *reader) skip(p piece) bool {
	rd.skipped += len(p.content)
	var cut bool
	if filter := rd.opts.Filter; filter != nil {
		_, _, cut = filter(0, len(p.content))
	}
	if cut || rd.skipped > rd.sizes.skip {
		rd.fail(ErrResumeCut)
		return false
	}
	return true
}

// beginLine asks the filter and the replay about the line whose head is p, and says whether the line is read. When it
// is not, the line is dropped, or the filter cut the read.
func (rd *reader) beginLine(p piece) (bool, bool) {
	var gap bool
	rd.dropLine, rd.lineReplay, rd.lineLast = false, false, false
	if filter := rd.opts.Filter; filter != nil {
		keep, g, cut := filter(p.ts, len(p.content))
		if cut {
			rd.fail(ErrResumeCut)
			return false, false
		}
		if !keep {
			rd.dropLine, rd.skipped = true, len(p.content)
			return false, false
		}
		gap = g
	}
	if take := rd.opts.Replay; take != nil {
		rd.lineReplay, rd.lineLast = take()
	}
	return gap, true
}

// reserve makes room in the slab for n more bytes. The slab is grown here and nowhere else, to what is asked for, so
// that no append of a body makes a buffer that this has not sized.
func (rd *reader) reserve(n int) {
	if rd.slab == nil {
		rd.slab = make([]byte, 0, max(n, rd.hintBytes))
		return
	}
	if cap(rd.slab)-len(rd.slab) >= n {
		return
	}
	bigger := make([]byte, len(rd.slab), max(len(rd.slab)+n, min(growth*cap(rd.slab), rd.sizes.chunkBytes+maxSGRBytes)))
	copy(bigger, rd.slab)
	rd.slab = bigger
}

// add copies the body of a piece into the slab, under the body rule, and hands the chunk over when it is full.
//
// A piece whose text the rule does not change is copied as it is, whole. A piece that it changes is repaired a segment
// at a time, each segment at most the room that the chunk has left (and a colour sequence that it ends in), and the
// chunk is handed over between segments: what a line that the rule makes three times longer costs in memory is a chunk,
// and not the line. The rows of the segments are the rows of the one line, and only the first has its time and its
// severity. A body is cut into rows of at most the limit of a body, between characters and between colour sequences.
func (rd *reader) add(p piece, level severity.Severity, gap bool) bool {
	rest := p.content
	first, repaired := true, false
	for {
		if rd.rows == nil {
			rd.rows = make([]Row, 0, rd.hintRows)
		}
		from := signals.LogBodyChange(rest)
		start := len(rd.slab)
		var consumed int
		if from == len(rest) {
			rd.reserve(len(rest))
			rd.slab = append(rd.slab, rest...)
			consumed = len(rest)
		} else {
			repaired = true
			budget := max(rd.sizes.chunkBytes-len(rd.slab)-from, 1)
			// A byte that the rule changes makes at most three, so the room that is needed is three times what is left
			// of the piece, and no more than a chunk: a line is not given the room of a chunk that it will not use. The
			// room that is not used is paid for in the credit of the chunk, as the room that is.
			need := from + min(expansion*(len(rest)-from), budget+maxSGRBytes)
			rd.reserve(need)
			rd.slab = append(rd.slab, rest[:from]...)
			rd.slab, consumed = signals.AppendLogBodyRepaired(rd.slab, rest, from, budget)
			rd.credit += int64(max(need-(len(rd.slab)-start), 0))
		}
		rest = rest[consumed:]
		rd.addRows(start, p, level, gap, first, repaired, len(rest) == 0)
		first = false
		if len(rd.rows) >= rd.sizes.chunkRows || len(rd.slab) >= rd.sizes.chunkBytes {
			if !rd.flush() {
				return false
			}
		}
		if len(rest) == 0 {
			return true
		}
	}
}

// addRows makes the rows of the body that is in the slab from start: one, or the rows that a body longer than the limit
// of a body is cut into. first says that the body is the start of the piece, and end that it is the end of it, which
// is the end of the line when the piece is the last of its line.
func (rd *reader) addRows(start int, p piece, level severity.Severity, gap, first, repaired, end bool) {
	total := len(rd.slab) - start
	for off := 0; ; first = false {
		n := total - off
		if n > rd.sizes.body {
			n = signals.LogBodySplit(rd.slab[start+off:], rd.sizes.body)
		}
		row := Row{Off: start + off, Len: n, Replay: rd.lineReplay, Repaired: repaired}
		if first {
			row.Time, row.Severity, row.Gap = p.ts, level, gap
		}
		off += n
		row.Last = off >= total && end && p.final && rd.lineLast
		rd.rows = append(rd.rows, row)
		rd.credit += LineCredit(n)
		if off >= total {
			return
		}
	}
}
