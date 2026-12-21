package logs

import (
	"bufio"
	"errors"
	"io"
	"time"
	"unicode/utf8"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// errScanStopped is what scanLines returns when its caller stopped it.
var errScanStopped = errors.New("line scan stopped")

// EndedError is what a log source returns, in place of io.EOF, to say that it has no stream to give and will have
// none, and
// why. It is not a failure. The last line of a stream that ends with it is delivered, as it is at io.EOF.
type EndedError struct {
	// Reason is public words, which the session shows for the source.
	Reason string
}

func (e EndedError) Error() string { return "the log source ended" }

// endedBy reports whether err is an EndedError, as a value or as a pointer, or wraps one.
func endedBy(err error) bool {
	var value EndedError
	var pointer *EndedError
	return errors.As(err, &value) || errors.As(err, &pointer)
}

// hookReader calls before ahead of every read of the stream.
type hookReader struct {
	r      io.Reader
	before func()
}

func (h *hookReader) Read(p []byte) (int, error) {
	if h.before != nil {
		h.before()
	}
	return h.r.Read(p)
}

// piece is a line, or a piece of a long one, that the scan delivers. Its content is only valid until emit returns.
type piece struct {
	// ts is the timestamp that began the line in microseconds, and zero when it has none, and for a piece after the
	// first of a long line.
	ts      int64
	content []byte
	// head is true for the first piece of a line, and only the head of a line holds its timestamp.
	head bool
	// final is true for the last piece of a line. A line that is cut in pieces has at least one more after every piece
	// that is not final.
	final bool
}

// splitAt returns where to cut b, which is longer than limit, so that no more than limit bytes are kept and a character
// is not cut in two: limit, or the start of the character that limit falls in. Bytes that are not a character are cut
// where limit falls.
func splitAt(b []byte, limit int) int {
	if utf8.RuneStart(b[limit]) {
		return limit
	}
	for back := 1; back < utf8.UTFMax && back <= limit; back++ {
		if i := limit - back; utf8.RuneStart(b[i]) {
			if utf8.FullRune(b[i:limit]) {
				return limit
			}
			return i
		}
	}
	return limit
}

// splitter cuts a stream into lines for scanLines.
type splitter struct {
	emit  func(piece) bool
	limit int
	// continuation is true after the first piece of a line that was cut at the limit: only the head of a line holds its
	// timestamp.
	continuation bool
}

// piece delivers one line, or one piece of a long one.
func (s *splitter) piece(p []byte, final bool) bool {
	head := !s.continuation
	var ts int64
	if head {
		ts, p = splitTimestamp(p)
	}
	s.continuation = true
	return s.emit(piece{ts: ts, content: p, head: head, final: final})
}

// cut delivers a line that is complete, as one line or as pieces of at most the limit.
func (s *splitter) cut(line []byte) bool {
	if n := len(line); n > 0 && line[n-1] == '\r' {
		line = line[:n-1]
	}
	for len(line) > s.limit {
		n := splitBody(line, s.limit)
		if !s.piece(line[:n], false) {
			return false
		}
		line = line[n:]
	}
	ok := len(line) == 0 && s.continuation || s.piece(line, true)
	s.continuation = false
	return ok
}

// scanLines reads r to its end, or its first error, and calls emit for every line: its timestamp in epoch microseconds,
// zero when it has none, and its content without the timestamp, the line break or a carriage return. The content is
// only
// valid until emit returns.
//
// A line is cut while it is read. What the scan holds of a line is at most the limit, a read buffer and the bytes that
// a cut looks ahead: when more than
// the limit has come and the line goes on, the first limit bytes go out as a piece, at a character boundary, and the
// line is not held to its end. A long line comes as several pieces, each at most the limit, and only the first is a
// head. The last line of a stream that ends without a line break is delivered at its end, at io.EOF and at an
// EndedError, which ends the stream with a reason; the head of a line that any other error cut off is not, because the
// stream that goes on from there gives the line whole. An EndedError is returned, and io.EOF is not. beforeRead is
// called each time the scanner needs more bytes, so that the caller can pass on what it holds before a read blocks.
// emit returns false to stop the scan, which then returns errScanStopped.
func scanLines(r io.Reader, sz sizes, beforeRead func(), emit func(piece) bool) error {
	br := bufio.NewReaderSize(&hookReader{r: r, before: beforeRead}, sz.buffer)
	s := splitter{emit: emit, limit: sz.line}
	var carry []byte // the head of a line that did not fit the buffer
	for {
		part, err := br.ReadSlice('\n')
		switch {
		case err == nil:
			line := part[:len(part)-1]
			if len(carry) > 0 {
				carry = append(carry, line...)
				line = carry
			}
			if !s.cut(line) {
				return errScanStopped
			}
			carry = carry[:0]
		case errors.Is(err, bufio.ErrBufferFull):
			carry = append(carry, part...)
			// A cut waits for the bytes after it that say whether it falls inside a colour sequence.
			for len(carry) >= sz.line+maxSGRBytes {
				n := splitBody(carry, sz.line)
				// The cut waits for at least maxSGRBytes bytes after the piece, so the line goes on.
				if !s.piece(carry[:n], false) {
					return errScanStopped
				}
				// The rest moves to the front, so that the buffer that holds it is the one that it grows in.
				carry = carry[:copy(carry, carry[n:])]
			}
		default:
			return s.finish(append(carry, part...), err)
		}
	}
}

// finish ends the scan at the error that the stream returned, with the bytes that no line break ended: the last line of
// a stream that ended, which is delivered, and nothing of a stream that failed.
func (s *splitter) finish(last []byte, err error) error {
	isEnded := endedBy(err)
	if !isEnded && !errors.Is(err, io.EOF) {
		return err
	}
	if len(last) > 0 && !s.cut(last) {
		return errScanStopped
	}
	if isEnded {
		return err
	}
	return nil
}

const timestampMinLen = len("2006-01-02T15:04:05")

func digit(b byte) bool { return b >= '0' && b <= '9' }

// num reads n digits at the start of b.
//
//nolint:mnd // Decimal digits.
func num(b []byte, n int) (int, bool) {
	v := 0
	for i := range n {
		if !digit(b[i]) {
			return 0, false
		}
		v = v*10 + int(b[i]-'0')
	}
	return v, true
}

//nolint:mnd // The days of the months of the calendar.
func daysIn(year, month int) int {
	switch month {
	case 2:
		if year%4 == 0 && (year%100 != 0 || year%400 == 0) {
			return 29
		}
		return 28
	case 4, 6, 9, 11:
		return 30
	}
	return 31
}

// splitTimestamp reads the RFC 3339 timestamp that starts a line: with a zone, or, when it has no fraction, without one
// (read as UTC). It returns the timestamp in epoch microseconds and the rest of the line without the spaces that follow
// it; a line that does not start with one, or whose time is beyond what a frame holds (signals.MaxSafeInt), comes back
// whole with zero.
//
//nolint:cyclop,funlen,gocognit,gocyclo,mnd // An RFC 3339 time, field by field: its offsets are its definition.
func splitTimestamp(line []byte) (int64, []byte) {
	if len(line) < timestampMinLen || !digit(line[0]) {
		return 0, line
	}
	if line[4] != '-' || line[7] != '-' || line[10] != 'T' || line[13] != ':' || line[16] != ':' {
		return 0, line
	}
	year, ok1 := num(line[0:], 4)
	month, ok2 := num(line[5:], 2)
	day, ok3 := num(line[8:], 2)
	hour, ok4 := num(line[11:], 2)
	minute, ok5 := num(line[14:], 2)
	second, ok6 := num(line[17:], 2)
	digitsRead := ok1 && ok2 && ok3 && ok4 && ok5 && ok6
	if !digitsRead || month < 1 || month > 12 || day < 1 ||
		day > daysIn(year, month) || hour > 23 || minute > 59 || second > 59 {
		return 0, line
	}
	i := timestampMinLen
	micros := 0
	fraction := false
	if i < len(line) && line[i] == '.' {
		fraction = true
		i++
		digits := 0
		for i < len(line) && digit(line[i]) {
			if digits < 6 {
				micros = micros*10 + int(line[i]-'0')
			}
			digits++
			i++
		}
		if digits == 0 {
			return 0, line
		}
		for ; digits < 6; digits++ {
			micros *= 10
		}
	}
	offset := 0
	switch {
	case i < len(line) && line[i] == 'Z':
		i++
	case i < len(line) && (line[i] == '+' || line[i] == '-'):
		if i+6 > len(line) || line[i+3] != ':' {
			return 0, line
		}
		oh, okh := num(line[i+1:], 2)
		om, okm := num(line[i+4:], 2)
		if !okh || !okm || oh > 23 || om > 59 {
			return 0, line
		}
		offset = oh*3600 + om*60
		if line[i] == '-' {
			offset = -offset
		}
		i += 6
	case fraction:
		return 0, line
	}
	at := time.Date(year, time.Month(month), day, hour, minute, second, 0, time.UTC)
	ts := at.Unix()*1_000_000 + int64(micros) - int64(offset)*1_000_000
	if ts > signals.MaxSafeInt || ts < -signals.MaxSafeInt {
		// A time that a window cannot hold is words, not a time: the line keeps it.
		return 0, line
	}
	for i < len(line) && line[i] == ' ' {
		i++
	}
	return ts, line[i:]
}
