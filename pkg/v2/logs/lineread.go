package logsv2

import (
	"bufio"
	"errors"
	"io"
	"time"
)

// errScanStopped is what scanLines returns when its caller stopped it.
var errScanStopped = errors.New("line scan stopped")

const scanBufferSize = 64 << 10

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

// splitter cuts a stream into lines for scanLines.
type splitter struct {
	emit func(ts int64, content []byte) bool
	// continuation is true after the first piece of a line that was cut at MaxLineBytes: only
	// the head of a line holds its timestamp.
	continuation bool
}

// piece delivers one line, or one piece of a long one.
func (s *splitter) piece(p []byte) bool {
	var ts int64
	if !s.continuation {
		ts, p = splitTimestamp(p)
	}
	s.continuation = true
	return s.emit(ts, p)
}

// cut delivers a line that is complete, as one line or as pieces of MaxLineBytes.
func (s *splitter) cut(line []byte) bool {
	if n := len(line); n > 0 && line[n-1] == '\r' {
		line = line[:n-1]
	}
	for len(line) > MaxLineBytes {
		if !s.piece(line[:MaxLineBytes]) {
			return false
		}
		line = line[MaxLineBytes:]
	}
	ok := len(line) == 0 && s.continuation || s.piece(line)
	s.continuation = false
	return ok
}

// scanLines reads r to its end, or its first error, and calls emit for every line: its
// timestamp in epoch microseconds, zero when it has none, and its content without the
// timestamp, the line break or a carriage return. The content is only valid until emit
// returns. A line longer than MaxLineBytes comes as several lines. The last line of a stream
// that ends without a line break is delivered at its end, at io.EOF and at an EndedError, which
// ends the stream with a reason; the head of a line that any other error cut off is not, because
// the stream that goes on from there gives the line whole. An EndedError is returned, and io.EOF
// is not. beforeRead is called each time the scanner needs more bytes, so that the caller can
// pass on what it holds before a read blocks. emit returns false to stop the scan, which then
// returns errScanStopped.
func scanLines(r io.Reader, beforeRead func(), emit func(ts int64, content []byte) bool) error {
	br := bufio.NewReaderSize(&hookReader{r: r, before: beforeRead}, scanBufferSize)
	s := splitter{emit: emit}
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
			for len(carry) > MaxLineBytes {
				if !s.piece(carry[:MaxLineBytes]) {
					return errScanStopped
				}
				carry = carry[MaxLineBytes:]
			}
		default:
			_, ended := endedReason(err)
			if !ended && !errors.Is(err, io.EOF) {
				return err
			}
			if len(carry) > 0 || len(part) > 0 {
				carry = append(carry, part...)
				if !s.cut(carry) {
					return errScanStopped
				}
			}
			if ended {
				return err
			}
			return nil
		}
	}
}

const timestampMinLen = len("2006-01-02T15:04:05")

func digit(b byte) bool { return b >= '0' && b <= '9' }

// num reads n digits at the start of b.
func num(b []byte, n int) (v int, ok bool) {
	for i := range n {
		if !digit(b[i]) {
			return 0, false
		}
		v = v*10 + int(b[i]-'0')
	}
	return v, true
}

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

// splitTimestamp reads the RFC 3339 timestamp that starts a line: with a zone, or, when it
// has no fraction, without one (read as UTC). It returns the timestamp in epoch microseconds
// and the rest of the line without the spaces that follow it; a line that does not start with
// one comes back whole with zero.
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
	if !(ok1 && ok2 && ok3 && ok4 && ok5 && ok6) || month < 1 || month > 12 || day < 1 ||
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
	for i < len(line) && line[i] == ' ' {
		i++
	}
	return ts, line[i:]
}
