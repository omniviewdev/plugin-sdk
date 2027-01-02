package scan

import (
	"bytes"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// json reads a line that is one JSON object. The fields of an object inside it are named by their path, and a list is
// one field.
func (s *Scanner) json() FormatID {
	i := s.space(0)
	if s.at(i) != '{' {
		return ""
	}
	end, ok := s.object(i, 1, true)
	if !s.cut && (!ok || s.space(end) != len(s.text)) {
		return ""
	}
	s.levelOfMessage()
	return JSON
}

// fail ends the reading of a line that is not JSON. A line that is too long to be read whole breaks off in the same
// way, and then what was read stands.
func (s *Scanner) fail(i int) (int, bool) {
	if i >= len(s.text) && s.short {
		s.cut = true
	}
	return 0, false
}

// object reads the object that begins at text[i], and returns the index after it. Its values are fields when named.
func (s *Scanner) object(i, depth int, named bool) (int, bool) {
	if depth > MaxDepth {
		s.cut = true
		return 0, false
	}
	s.mark(i, i+1, KindPunct)
	base := len(s.path)
	i = s.space(i + 1)
	if s.at(i) == '}' {
		s.mark(i, i+1, KindPunct)
		return i + 1, true
	}
	for {
		var ok bool
		if i, ok = s.key(i, named); !ok {
			return 0, false
		}
		if i, ok = s.value(i, depth, named); !ok || s.cut {
			return 0, false
		}
		s.path = s.path[:base]
		i = s.space(i)
		c := s.at(i)
		if c != ',' && c != '}' {
			return s.fail(i)
		}
		s.mark(i, i+1, KindPunct)
		i++
		if c == '}' {
			return i, true
		}
		i = s.space(i)
	}
}

// key reads a key and its colon, and adds the key to the path. It returns where the value begins.
func (s *Scanner) key(i int, named bool) (int, bool) {
	if s.at(i) != '"' {
		return s.fail(i)
	}
	end, escaped, ok := s.stringEnd(i + 1)
	if !ok {
		return s.fail(end)
	}
	s.mark(i, end+1, KindKey)
	if named {
		if name := s.text[i+1 : end]; escaped {
			s.path = unescape(s.path, name)
		} else {
			s.path = append(s.path, name...)
		}
		if len(s.path) > MaxKey {
			s.cut = true
			return 0, false
		}
	}
	i = s.space(end + 1)
	if s.at(i) != ':' {
		return s.fail(i)
	}
	s.mark(i, i+1, KindPunct)
	return s.space(i + 1), true
}

func (s *Scanner) value(i, depth int, named bool) (int, bool) {
	c := s.at(i)
	switch c {
	case '"':
		end, escaped, ok := s.stringEnd(i + 1)
		if !ok {
			return s.fail(end)
		}
		kind := KindText
		if named {
			kind = s.quoted(s.path, i+1, end, escaped)
		}
		s.mark(i, end+1, kind)
		return end + 1, true
	case '{':
		if named {
			s.path = append(s.path, '.')
		}
		return s.object(i, depth+1, named)
	case '[':
		end, ok := s.list(i, depth+1)
		if ok && named {
			s.field(s.path, i, end, KindText)
		}
		return end, ok
	}
	end, kind := i, KindNumber
	if c == '-' || isDigit(c) {
		for end++; end < len(s.text) && (isDigit(s.text[end]) || strings.IndexByte(".eE+-", s.text[end]) >= 0); {
			end++
		}
		if end == len(s.text) {
			return s.fail(end)
		}
	} else if end, kind = s.word3(i); kind == KindNone {
		return s.fail(end)
	}
	if named {
		kind = s.field(s.path, i, end, kind)
	}
	s.mark(i, end, kind)
	return end, true
}

// word3 reads one of the three words of JSON: true, false and null. It returns the end of the text when the text
// breaks off inside one.
func (s *Scanner) word3(i int) (int, Kind) {
	rest := s.text[min(i, len(s.text)):]
	for _, w := range [...]struct {
		word string
		kind Kind
	}{{"true", KindBool}, {"false", KindBool}, {null, KindNull}} {
		n := min(len(w.word), len(rest))
		if string(rest[:n]) != w.word[:n] {
			continue
		}
		if n < len(w.word) {
			return len(s.text), KindNone
		}
		return i + n, w.kind
	}
	return i, KindNone
}

func (s *Scanner) list(i, depth int) (int, bool) {
	if depth > MaxDepth {
		s.cut = true
		return 0, false
	}
	s.mark(i, i+1, KindPunct)
	i = s.space(i + 1)
	if s.at(i) == ']' {
		s.mark(i, i+1, KindPunct)
		return i + 1, true
	}
	for {
		var ok bool
		if i, ok = s.value(i, depth, false); !ok || s.cut {
			return 0, false
		}
		i = s.space(i)
		c := s.at(i)
		if c != ',' && c != ']' {
			return s.fail(i)
		}
		s.mark(i, i+1, KindPunct)
		i++
		if c == ']' {
			return i, true
		}
		i = s.space(i)
	}
}

// quoted adds the field whose value is the string text[start:end]. It returns the kind to show the string as, which is
// text for everything but a time and what has a role.
func (s *Scanner) quoted(name []byte, start, end int, escaped bool) Kind {
	value := s.ownText(start, end, escaped)
	kind := s.kindOf(s.r.Bytes(s.text, value))
	if kind == KindNull { // the word, and not the absence of a value
		kind = KindText
	}
	kind = s.fieldOf(name, span(start, end), value, kind)
	if kind == KindTime || kind > KindMethod || s.cut {
		return kind
	}
	return KindText
}

// ownText is the quoted string text[start:end] without its escapes.
func (s *Scanner) ownText(start, end int, escaped bool) Text {
	if !escaped {
		return Text{Range: span(start, end), Owned: false}
	}
	from := len(s.r.Own)
	s.r.Own = unescape(s.r.Own, s.text[start:end])
	return Text{Range: span(from, len(s.r.Own)), Owned: true}
}

// unescape appends to dst the text that a quoted string stands for. An escape that it does not know stays as it is.
func unescape(dst, b []byte) []byte {
	for {
		i := bytes.IndexByte(b, '\\')
		if i < 0 || i+1 == len(b) {
			return append(dst, b...)
		}
		dst = append(dst, b[:i]...)
		c := b[i+1]
		size := 2
		switch c {
		case '"', '\\', '/', '\'':
			dst = append(dst, c)
		case 'n':
			dst = append(dst, '\n')
		case 't':
			dst = append(dst, '\t')
		case 'r':
			dst = append(dst, '\r')
		case 'b':
			dst = append(dst, '\b')
		case 'f':
			dst = append(dst, '\f')
		case 'u':
			var r rune
			if r, size = unicodeEscape(b[i:]); size > 0 {
				dst = utf8.AppendRune(dst, r)
				break
			}
			fallthrough
		default:
			size = 2
			dst = append(dst, '\\', c)
		}
		b = b[i+size:]
	}
}

// unicodeEscape reads the \u0000 that b begins with, or the two that make one character. It returns its length, 0 when
// it is none.
func unicodeEscape(b []byte) (rune, int) {
	const size = len(`\u0000`)
	hex := func(b []byte) rune {
		if len(b) < size || b[0] != '\\' || b[1] != 'u' {
			return -1
		}
		n, err := strconv.ParseUint(string(b[2:size]), 16, 16)
		if err != nil {
			return -1
		}
		return rune(n)
	}
	r := hex(b)
	if r < 0 {
		return 0, 0
	}
	if utf16.IsSurrogate(r) {
		if pair := utf16.DecodeRune(r, hex(b[size:])); pair != utf8.RuneError {
			return pair, 2 * size //nolint:mnd // Both halves.
		}
	}
	return r, size
}
