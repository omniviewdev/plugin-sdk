package promql

import (
	"errors"
	"math"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// maxDepth bounds how deep a value that the decoder skips may nest, so that a body of brackets costs a few frames of
// the stack and not the stack.
const maxDepth = 32

const (
	micros     = 1_000_000
	maxSeconds = signals.MaxSafeInt / micros
	decimal    = 10
	hexBase    = 16
	hexDigits  = 4
	// escapeLead is the backslash and the letter that lead a \uXXXX escape.
	escapeLead = 2
	// caseBit is what a letter of ASCII has set in its lowercase form.
	caseBit = 0x20
)

// scanner reads JSON from a body that it does not copy. It does not build a value: the decoder asks for what it wants
// and the scanner steps over the rest, so that a point costs no allocation. A call that cannot read what it asks for
// returns false, and the scanner is then of no more use.
type scanner struct {
	b   []byte
	pos int
	// inexact is set when a time has digits past the microsecond that are not zero, and so cannot be held exactly.
	inexact bool
}

func (s *scanner) skipSpace() {
	for s.pos < len(s.b) {
		switch s.b[s.pos] {
		case ' ', '\t', '\n', '\r':
			s.pos++
		default:
			return
		}
	}
}

// peek returns the next byte that is not space, and zero at the end.
func (s *scanner) peek() byte {
	s.skipSpace()
	if s.pos >= len(s.b) {
		return 0
	}
	return s.b[s.pos]
}

// eat steps over c if it is the next byte that is not space.
func (s *scanner) eat(c byte) bool {
	if s.peek() != c {
		return false
	}
	s.pos++
	return true
}

// atEnd reports whether only space is left.
func (s *scanner) atEnd() bool {
	s.skipSpace()
	return s.pos == len(s.b)
}

// text reads a string and returns what is between its quotes, as the body has it, and whether it holds an escape.
func (s *scanner) text() ([]byte, bool, bool) {
	if !s.eat('"') {
		return nil, false, false
	}
	start, escaped := s.pos, false
	for i := start; i < len(s.b); i++ {
		switch c := s.b[i]; {
		case c == '"':
			s.pos = i + 1
			return s.b[start:i], escaped, true
		case c == '\\':
			escaped = true
			i++
		case c < ' ':
			return nil, false, false
		}
	}
	return nil, false, false
}

// plain reads a string that has no escape, and returns what is between its quotes.
func (s *scanner) plain() ([]byte, bool) {
	raw, escaped, ok := s.text()
	return raw, ok && !escaped
}

// members reads an object, and calls visit for each member with its key, as the body has it, and whether it holds an
// escape. visit reads the member's value, and returns false when it cannot.
func (s *scanner) members(visit func(key []byte, escaped bool) bool) bool {
	if !s.eat('{') {
		return false
	}
	if s.eat('}') {
		return true
	}
	for {
		key, escaped, ok := s.text()
		if !ok || !s.eat(':') || !visit(key, escaped) {
			return false
		}
		if !s.eat(',') {
			return s.eat('}')
		}
	}
}

// elements reads an array, and calls visit for each element, which reads its value and returns false when it cannot.
func (s *scanner) elements(visit func() bool) bool {
	if !s.eat('[') {
		return false
	}
	if s.eat(']') {
		return true
	}
	for {
		if !visit() {
			return false
		}
		if !s.eat(',') {
			return s.eat(']')
		}
	}
}

// skip steps over a value of any kind.
func (s *scanner) skip(depth int) bool {
	if depth > maxDepth {
		return false
	}
	switch s.peek() {
	case '{':
		return s.members(func([]byte, bool) bool { return s.skip(depth + 1) })
	case '[':
		return s.elements(func() bool { return s.skip(depth + 1) })
	case '"':
		_, _, ok := s.text()
		return ok
	default:
		return s.word()
	}
}

// word steps over a number, true, false or null.
func (s *scanner) word() bool {
	start := s.pos
	for s.pos < len(s.b) && isWordByte(s.b[s.pos]) {
		s.pos++
	}
	token := s.b[start:s.pos]
	switch string(token) {
	case "true", "false", "null":
		return true
	}
	if len(token) == 0 || (token[0] != '-' && !isDigit(token[0])) {
		return false
	}
	_, err := strconv.ParseFloat(string(token), 64)
	return err == nil || errors.Is(err, strconv.ErrRange)
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isWordByte(c byte) bool {
	return isDigit(c) || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '-' || c == '+' || c == '.'
}

// timestamp reads a time in seconds, with a fraction, and returns it in microseconds. A digit of the fraction after the
// sixth must be zero, and a time that is negative, that has an exponent, that has a digit that would be lost, or
// that is beyond what a frame holds is refused, so that a value is never taken for another time's. The scanner says
// that a digit would be lost in inexact.
func (s *scanner) timestamp() (int64, bool) {
	s.skipSpace()
	i, start := s.pos, s.pos
	var seconds int64
	for i < len(s.b) && isDigit(s.b[i]) {
		seconds = seconds*decimal + int64(s.b[i]-'0')
		if seconds > maxSeconds {
			return 0, false
		}
		i++
	}
	if i == start {
		return 0, false
	}
	at := seconds * micros
	if i < len(s.b) && s.b[i] == '.' {
		i++
		first, scale := i, int64(micros/decimal)
		for i < len(s.b) && isDigit(s.b[i]) {
			if scale > 0 {
				at += int64(s.b[i]-'0') * scale
				scale /= decimal
			} else if s.b[i] != '0' {
				s.inexact = true
				return 0, false
			}
			i++
		}
		if i == first {
			return 0, false
		}
	}
	if i < len(s.b) && isWordByte(s.b[i]) || at > signals.MaxSafeInt {
		return 0, false
	}
	s.pos = i
	return at, true
}

// sample is one point of a series: a time in microseconds, and a value that is not there when gap is true.
type sample struct {
	t   int64
	v   float64
	gap bool
}

// sample reads a pair of a time and a value, as the API writes a point: [1435781430.781,"1.5"]. A value that is NaN, or
// infinite, or too large for a float, is a gap, and so is the stale marker, which the API writes as NaN.
func (s *scanner) sample() (sample, bool) {
	var out sample
	if !s.eat('[') {
		return out, false
	}
	t, ok := s.timestamp()
	if !ok || !s.eat(',') {
		return out, false
	}
	raw, ok := s.plain()
	if !ok {
		return out, false
	}
	v, err := strconv.ParseFloat(string(raw), 64)
	out.t = t
	switch {
	case err != nil && !errors.Is(err, strconv.ErrRange):
		return out, false
	case err != nil || math.IsNaN(v) || math.IsInf(v, 0):
		out.gap = true
	default:
		out.v = v
	}
	return out, s.eat(']')
}

// unquote returns the text of a string as the body has it between its quotes, with its escapes read. A lone surrogate
// is U+FFFD, as encoding/json reads it.
func unquote(raw []byte, escaped bool) (string, bool) {
	if !escaped {
		return string(raw), true
	}
	out := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			out = append(out, raw[i])
			continue
		}
		i++
		if i >= len(raw) {
			return "", false
		}
		var ok bool
		if out, i, ok = appendEscape(out, raw, i); !ok {
			return "", false
		}
	}
	return string(out), true
}

// appendEscape reads the escape whose letter is raw[i], and appends what it stands for. It returns the index of the
// last byte that it read.
func appendEscape(out, raw []byte, i int) ([]byte, int, bool) {
	switch raw[i] {
	case '"', '\\', '/':
		return append(out, raw[i]), i, true
	case 'b':
		return append(out, '\b'), i, true
	case 'f':
		return append(out, '\f'), i, true
	case 'n':
		return append(out, '\n'), i, true
	case 'r':
		return append(out, '\r'), i, true
	case 't':
		return append(out, '\t'), i, true
	case 'u':
		r, ok := hex4(raw, i+1)
		if !ok {
			return nil, i, false
		}
		i += hexDigits
		if utf16.IsSurrogate(r) {
			if low, paired := pairedLow(raw, i+1); paired {
				r, i = utf16.DecodeRune(r, low), i+escapeLead+hexDigits
			} else {
				r = utf8.RuneError
			}
		}
		return utf8.AppendRune(out, r), i, true
	default:
		return nil, i, false
	}
}

// pairedLow reads \uXXXX at raw[i:] when it is a low surrogate.
func pairedLow(raw []byte, i int) (rune, bool) {
	if i+1 >= len(raw) || raw[i] != '\\' || raw[i+1] != 'u' {
		return 0, false
	}
	r, ok := hex4(raw, i+escapeLead)
	return r, ok && r >= 0xDC00 && r <= 0xDFFF
}

// hex4 reads four hex digits at raw[i:].
func hex4(raw []byte, i int) (rune, bool) {
	if i+hexDigits > len(raw) {
		return 0, false
	}
	var r rune
	for _, c := range raw[i : i+hexDigits] {
		switch {
		case isDigit(c):
			r = r*hexBase + rune(c-'0')
		case c|caseBit >= 'a' && c|caseBit <= 'f':
			r = r*hexBase + rune(c|caseBit-'a') + decimal
		default:
			return 0, false
		}
	}
	return r, true
}
