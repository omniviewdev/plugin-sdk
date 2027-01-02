package scan

import (
	"bytes"
	"strings"
)

const (
	// minPairs is how many pairs make a line logfmt, when they are also more than its other words.
	minPairs = 2
	// headWords is how many words at the start of a line may hold its own time.
	headWords = 2
	// maxClosers is how many closing brackets and commas a value leaves to the text around it.
	maxClosers = 4
)

// freeText reads every line that has no other format, logfmt among them: a line that is mostly key=value is logfmt,
// and in any other line the pairs are fields as well. It also gives a JSON line that breaks off in the middle most of
// its fields.
func (s *Scanner) freeText() FormatID {
	pairs, words := s.words(0)
	id := Plain
	if pairs >= minPairs && pairs > words {
		id = Logfmt
	}
	if id == Plain || s.told == roleNone {
		end := len(s.text)
		for end > 0 && isSpace(s.text[end-1]) {
			end--
		}
		s.r.Message = Text{Range: span(0, end), Owned: false}
	}
	s.levelOfMessage()
	return id
}

// words reads free text from text[i] on: pairs, times, numbers, addresses, ids, URLs, paths and quoted strings. It
// returns how many pairs and how many other words there are.
func (s *Scanner) words(i int) (int, int) {
	pairs, words := 0, 0
	for i < len(s.text) && !s.cut {
		next, found := s.token(i, pairs+words < headWords && s.told == roleNone)
		switch found {
		case aPair:
			pairs++
		case aWord:
			words++
		case nothing:
		}
		i = next
	}
	return pairs, words
}

// token is what stands at one place of a free text.
type token uint8

const (
	nothing token = iota // a space or punctuation
	aWord
	aPair
)

// token reads what begins at text[i] and returns the index after it. first says that a time here is the line's own.
func (s *Scanner) token(i int, first bool) (int, token) {
	c := s.text[i]
	if c == '"' || c == '\'' || c == '`' {
		if next := s.quote(i); next > i+1 {
			return next, aWord
		}
		return i + 1, nothing
	}
	if byteClass[c]&(isLetterByte|isDigitByte) == 0 && !s.beginsWord(i) {
		return i + 1, nothing
	}
	if first || isDigit(c) {
		if next := s.timeWord(i, first); next > i {
			return next, aWord
		}
	}
	end, shared := i+1, byteClass[c]
	for end < len(s.text) && byteClass[s.text[end]]&isStopByte == 0 {
		shared &= byteClass[s.text[end]]
		end++
	}
	if next := s.pair(i, end); next > end {
		return next, aPair
	}
	return s.plainWord(i, end, shared&isLetterByte != 0), aWord
}

// beginsWord reports whether a word begins at text[i] with a byte that is neither a letter nor a digit: a path, a
// negative number, or an IPv6 address.
func (s *Scanner) beginsWord(i int) bool {
	next := s.at(i + 1)
	afterStop := i == 0 || byteClass[s.text[i-1]]&isStopByte != 0
	switch s.text[i] {
	case '/':
		return next != '/' && byteClass[next]&isFarByte == 0 && (afterStop || s.text[i-1] == ':')
	case '-':
		return isDigit(next) && afterStop
	case ':':
		return next == ':'
	}
	return false
}

// timeWord marks the time that begins at text[i] and returns the index after it, or i when there is none. Near the
// start of the line, it is the line's own time.
func (s *Scanner) timeWord(i int, first bool) int {
	t, end, ok := s.timeAt(s.text, i)
	if !ok || end < len(s.text) && isWordByte(s.text[end]) {
		return i
	}
	if first {
		s.setTime(t)
	}
	s.mark(i, end, KindTime)
	return end
}

// plainWord marks a word that is no key. It returns the index after the word, which for a URL or a path may lie after
// end. letters says that it is made of letters alone, as most words are: those are no number, id, address, URL or path.
func (s *Scanner) plainWord(start, end int, letters bool) int {
	b := s.text
	if !letters && (b[start] == '/' || end-start > len("://") && isURL(b[start:end])) {
		for end < len(b) && byteClass[b[end]]&isFarByte == 0 {
			end++
		}
	}
	next := end
	for !letters && end > start+1 && strings.IndexByte(".:,;!?'*)]}", b[end-1]) >= 0 {
		end--
	}
	kind := constant(b[start:end])
	if !letters {
		kind = s.kindOf(b[start:end])
	}
	switch {
	case kind != KindText:
		s.mark(start, end, kind)
	case s.word == "" && s.r.Level == "" && start < levelWindow && b[start] != '/':
		var at Range
		s.word, at = findLevel(b, start, next, levelWindow)
		s.mark(int(at.Start), int(at.End), KindLevel)
	}
	return next
}

// quote reads the string whose quote stands at text[i]. It returns the index after the string, or i+1 when nothing
// closes it. A string with a colon and a value after it is a key, as in a piece of JSON.
func (s *Scanner) quote(i int) int {
	c := s.text[i]
	end := i
	switch {
	case c == '\'' && i > 0 && isWordByte(s.text[i-1]): // as in users' or don't
	case c != '"':
		end = i + 1 + bytes.IndexByte(s.text[i+1:], c)
	case !s.noQuote:
		if closing, _, ok := s.stringEnd(i + 1); ok {
			end = closing
		} else {
			s.noQuote = true
		}
	}
	if end <= i {
		return i + 1
	}
	if next := s.jsonPair(i, end); next > end {
		return next
	}
	if s.word == "" && s.r.Level == "" {
		s.word, _ = findLevel(s.text, i+1, end, levelWindow)
	}
	s.mark(i, end+1, KindText)
	return end + 1
}

// pair reads key=value, where the word text[start:end] may be the key. It returns the index after the value, or end
// when this is no pair.
func (s *Scanner) pair(start, end int) int {
	b := s.text
	equals := s.space(end)
	if s.at(equals) != '=' || s.at(equals+1) == '=' || !isLetter(b[start]) || end-start > MaxKey {
		return end
	}
	for _, c := range b[start:end] {
		if byteClass[c]&isKeyByte == 0 {
			return end
		}
	}
	value := equals + 1
	if equals > end { // "key = value", and never "key= value", which is a key without one
		value = s.space(value)
	}
	s.mark(start, end, KindKey)
	s.mark(equals, equals+1, KindPunct)
	return s.pairValue(b[start:end], value)
}

// jsonPair reads "key": value, where the string with its quotes at i and end may be the key. It returns the index after
// the value, or end when this is no pair. An object or a list is no value here: what it holds is read by itself.
func (s *Scanner) jsonPair(i, end int) int {
	name := s.text[i+1 : end]
	after := s.space(end + 1)
	if c := s.at(after); c != ':' && c != '=' || len(name) == 0 || len(name) > MaxKey {
		return end
	}
	for _, c := range name {
		if byteClass[c]&isKeyByte == 0 {
			return end
		}
	}
	value := s.space(after + 1)
	nested := false
	switch c := s.at(value); {
	case c == '{' || c == '[':
		nested = true
	case c == '"' || c == '\'' || c == '-' || isDigit(c):
	default:
		if _, kind := s.word3(value); kind == KindNone {
			return end
		}
	}
	s.mark(i, end+1, KindKey)
	s.mark(after, after+1, KindPunct)
	if nested {
		return value
	}
	return s.pairValue(name, value)
}

// pairValue reads the value that begins at text[i] and adds the field. It returns the index after the value.
func (s *Scanner) pairValue(name []byte, i int) int {
	b := s.text
	switch c := s.at(i); c {
	case '"':
		end, escaped, _ := s.stringEnd(i + 1)
		next := min(end+1, len(b))
		s.mark(i, next, s.quoted(name, i+1, end, escaped))
		return next
	case '\'':
		if n := bytes.IndexByte(b[i+1:], c); n >= 0 {
			end := i + 1 + n
			s.mark(i, end+1, s.quoted(name, i+1, end, false))
			return end + 1
		}
	}
	end := i
	for end < len(b) && !isSpace(b[end]) && (b[end] != ',' || !s.keyAt(end+1)) {
		end++
	}
	next := end
	for n := 0; n < maxClosers && end > i && s.closes(i, end-1); n++ {
		end--
	}
	s.mark(i, end, s.field(name, i, end, s.kindOf(b[i:end])))
	return next
}

// keyAt reports whether a key and its equals sign or colon begin at text[i].
func (s *Scanner) keyAt(i int) bool {
	start := i
	if s.at(i) == '"' {
		return true
	}
	for i < len(s.text) && byteClass[s.text[i]]&isKeyByte != 0 {
		i++
	}
	return i > start && s.at(i) == '='
}

// closes reports whether the last byte of the value text[start:last+1] belongs to the text around it: a comma, or a
// bracket that the value does not open.
func (s *Scanner) closes(start, last int) bool {
	var open byte
	switch s.text[last] {
	case ',', ';':
		return true
	case ')':
		open = '('
	case ']':
		open = '['
	case '}':
		open = '{'
	default:
		return false
	}
	return bytes.IndexByte(s.text[start:last], open) < 0
}
