package scan

import (
	"bytes"
	"unicode/utf8"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
)

// Scanner reads lines. It keeps its buffers between lines, so it is not safe for concurrent use.
type Scanner struct {
	// Near is a time close to that of the line, in microseconds since the Unix epoch, such as when the line arrived. Some
	// writers leave out the year, and it is taken from here. Such a time is not read while Near is zero.
	Near int64

	keys *Keys
	// r is the record that is being filled.
	r *Record
	// text is what is read: the line without its color codes, up to MaxLine. short says that the line goes on after it.
	text  []byte
	short bool
	// cut says that a limit was reached and that reading ends here.
	cut bool
	// word is the level of the first level word. It counts when no field states a level.
	word severity.Severity
	// told says how sure the message is.
	told role
	// noQuote is set once a quote has no partner, so that no quote after it looks for one again.
	noQuote bool

	path  []byte // the name of the JSON field that is being read
	runs  []run
	spans []Span
}

// NewScanner returns a Scanner that names its fields in keys.
func NewScanner(keys *Keys) *Scanner {
	return &Scanner{keys: keys}
}

// A format reads s.text into s.r and returns its name, or "" when the text is not written so. A format does not depend
// on the lines before, so one log may mix them.
type format func(s *Scanner) FormatID

// formats are tried in order. Each of the first three has a shape that nobody writes by chance and refuses another
// line by its first bytes. The last one takes everything.
func formats() [4]format {
	return [...]format{(*Scanner).json, (*Scanner).klog, (*Scanner).access, (*Scanner).freeText}
}

// Scan reads the line into r, which it empties first. The line does not end in a line break. Scan keeps neither of
// them, and it allocates nothing once the buffers of r and of the scanner have grown to the size of the lines.
//
// A level that the source itself states is better than any that the line holds. Its caller sets it in r afterwards.
func (s *Scanner) Scan(line []byte, r *Record) {
	r.Styles, r.Own, r.Flags, r.clean = r.Styles[:0], r.Own[:0], 0, 0
	s.r = r
	s.take(line)
	clean := len(r.Own)
	flags := r.Flags
	for _, read := range formats() {
		r.Level, r.Time, r.Message = "", 0, Text{}
		r.Fields, r.Spans, r.Own = r.Fields[:0], r.Spans[:0], r.Own[:clean]
		r.Flags = flags
		s.cut, s.word, s.told, s.noQuote, s.path = false, "", roleNone, false, s.path[:0]
		if r.Format = read(s); r.Format != "" {
			break
		}
	}
	if s.cut {
		r.Flags |= FlagCut
	}
	if r.Level == "" {
		r.Level = s.word
	}
	if flags&FlagColored != 0 {
		s.color()
	}
	s.r, s.text = nil, nil
}

// take makes the text to read of the line.
func (s *Scanner) take(line []byte) {
	s.text, s.short = line, false
	if odd := firstOdd(line); odd < len(line) {
		if bytes.IndexByte(line[odd:], esc) >= 0 {
			line = s.strip(line)
		}
		if hidden(line) {
			s.r.Flags |= FlagHidden
		}
	}
	if len(s.text) > MaxLine {
		s.text, s.short = head(s.text), true
	}
	if s.short {
		s.r.Flags |= FlagCut
	}
}

// head returns the part of a line that is read: up to MaxLine, and no part of a character.
func head(line []byte) []byte {
	n := min(len(line), MaxLine)
	for i := n; i < len(line) && i > n-utf8.UTFMax; i-- {
		if utf8.RuneStart(line[i]) {
			return line[:i]
		}
	}
	return line[:n]
}

func span(start, end int) Range {
	return Range{uint32(start), uint32(end)} //nolint:gosec // A place in the text, which is at most MaxLine long.
}

// mark adds a span. Neighbors of one kind share one, which leaves fewer pieces to draw.
func (s *Scanner) mark(start, end int, kind Kind) {
	if end <= start || kind == KindNone || s.cut {
		return
	}
	spans := s.r.Spans
	if n := len(spans); n > 0 && spans[n-1].Kind == kind && int(spans[n-1].End) == start {
		spans[n-1].End = uint32(end) //nolint:gosec // At most MaxLine.
		return
	}
	if len(spans) == maxSpans {
		s.cut = true
		return
	}
	s.r.Spans = append(s.r.Spans, Span{Range: span(start, end), Kind: kind, Style: 0})
}

// field adds the field with this name and the value that stands at text[start:end]. It returns the kind to show the
// value as.
func (s *Scanner) field(name []byte, start, end int, kind Kind) Kind {
	return s.fieldOf(name, span(start, end), Text{Range: span(start, end), Owned: false}, kind)
}

func (s *Scanner) fieldOf(name []byte, at Range, value Text, kind Kind) Kind {
	if len(name) > MaxKey || len(s.r.Fields) == MaxFields {
		s.cut = true
		return KindNone
	}
	id, ok := s.keys.id(name)
	var as role
	if ok {
		s.r.Fields = append(s.r.Fields, Field{Key: id, At: at, Value: value, Kind: kind})
		as = s.keys.roles[id]
	} else {
		s.r.Flags |= FlagCut
		as = roleOf(name)
	}
	if as == roleNone {
		return kind
	}
	return s.apply(as, value, kind)
}

// apply takes what the field says about the line.
func (s *Scanner) apply(as role, value Text, kind Kind) Kind {
	b := s.r.Bytes(s.text, value)
	switch as {
	case roleLevel:
		if step := Level(b); step != "" {
			if s.r.Level == "" {
				s.r.Level = step
			}
			return KindLevel
		}
	case roleTime:
		t, ok := s.instant(b)
		if !ok {
			return kind
		}
		s.setTime(t)
		return KindTime
	case roleMessage, roleMaybeMessage:
		if kind == KindNull || s.told == roleMessage || s.told == as {
			return kind
		}
		s.r.Message, s.told = value, as
		return KindMessage
	case roleNone:
	}
	return kind
}

func (s *Scanner) setTime(t instant) {
	if s.r.Time != 0 || t.micros == 0 {
		return
	}
	s.r.Time = t.micros
	if !t.zoned {
		s.r.Flags |= FlagZoneAssumed
	}
}

// stringEnd returns where the quote stands that closes the string whose text begins at i, and whether the text holds
// a backslash. A string that nothing closes ends with the text.
func (s *Scanner) stringEnd(i int) (int, bool, bool) {
	start := i
	for {
		n := bytes.IndexByte(s.text[i:], '"')
		if n < 0 {
			return len(s.text), bytes.IndexByte(s.text[start:], '\\') >= 0, false
		}
		i += n
		back := i
		for back > start && s.text[back-1] == '\\' {
			back--
		}
		if (i-back)%2 == 0 {
			return i, bytes.IndexByte(s.text[start:i], '\\') >= 0, true
		}
		i++
	}
}

func (s *Scanner) space(i int) int {
	for i < len(s.text) && isSpace(s.text[i]) {
		i++
	}
	return i
}

// at returns the byte at i, or 0 after the end.
func (s *Scanner) at(i int) byte {
	if i < len(s.text) {
		return s.text[i]
	}
	return 0
}
