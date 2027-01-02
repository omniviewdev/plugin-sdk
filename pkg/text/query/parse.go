package query

import (
	"errors"
	"regexp/syntax"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/omniviewdev/plugin-sdk/pkg/text/scan"
)

const (
	// maxLength is the longest search, in bytes.
	maxLength = 16 << 10
	// maxDepth is how deep brackets and NOT may nest.
	maxDepth = 64
)

// The words and the names that have a meaning of their own.
const (
	wordAnd = "AND"
	wordOr  = "OR"
	wordNot = "NOT"

	fieldLevel   = "level"
	fieldPattern = "pattern"
)

// Query is a search that was read.
type Query struct {
	// Root is nil for an empty search, which every line matches, and for one that is not valid.
	Root Node
	// Tokens are the places of the search with their kinds, in order, to color it. Only space lies between them, also
	// when the search is not valid.
	Tokens []scan.Span
}

// Error says what is wrong with a search, and where.
type Error struct {
	At      scan.Range
	Message string
}

func (e *Error) Error() string { return e.Message }

// Parse reads a search. Its error is an *Error, the first one from the left, and the tokens are good beside it, so that
// a search can be colored while it is typed.
func Parse(text string) (Query, error) {
	const tooLong = "This search is too long"
	all := at(0, len(text))
	refuse := func(message string) (Query, error) {
		tokens := []scan.Span{{Range: all, Kind: scan.KindText, Style: 0}}
		return Query{Root: nil, Tokens: tokens}, &Error{At: all, Message: message}
	}
	switch {
	case len(text) > maxLength:
		return refuse(tooLong)
	case !utf8.ValidString(text):
		return refuse("This search is not valid UTF-8")
	}
	p := parser{text: text, i: 0, depth: 0, tokens: nil, err: nil}
	root := p.or()
	for p.i < len(text) { // or stops before a bracket that closes nothing
		p.fail(p.i, p.i+1, "This bracket closes nothing")
		p.mark(p.i+1, scan.KindPunct)
		p.or()
	}
	if p.err != nil {
		return Query{Root: nil, Tokens: p.tokens}, p.err
	}
	// The tree may print more than was written, as a backslash in quotes becomes two, and that must be read again.
	if root != nil && len(root.String()) > maxLength {
		return Query{Root: nil, Tokens: p.tokens}, &Error{At: all, Message: tooLong}
	}
	return Query{Root: root, Tokens: p.tokens}, nil
}

// parser reads on after an error, so that all of the search gets its tokens. What it returns is then of no use.
type parser struct {
	text   string
	i      int
	depth  int
	tokens []scan.Span
	err    *Error
}

func at(start, end int) scan.Range {
	return scan.Range{Start: uint32(start), End: uint32(end)} //nolint:gosec // No search is that long.
}

func (p *parser) fail(start, end int, message string) {
	if p.err == nil {
		p.err = &Error{At: at(start, end), Message: message}
	}
}

// mark makes a token of the text up to end, and goes there.
func (p *parser) mark(end int, kind scan.Kind) {
	if end > p.i {
		p.tokens = append(p.tokens, scan.Span{Range: at(p.i, end), Kind: kind, Style: 0})
		p.i = end
	}
}

func (p *parser) space() {
	p.i = len(p.text) - len(strings.TrimLeftFunc(p.text[p.i:], unicode.IsSpace))
}

// peek returns the byte at i, or 0 after the end.
func (p *parser) peek(i int) byte {
	if i < len(p.text) {
		return p.text[i]
	}
	return 0
}

// endsAt reports whether a word ends before text[i]: at a space, a bracket or the end.
func (p *parser) endsAt(i int) bool {
	r, _ := utf8.DecodeRuneInString(p.text[i:])
	return i == len(p.text) || r == '(' || r == ')' || unicode.IsSpace(r)
}

// keyword reports whether the next word is this one.
func (p *parser) keyword(word string) bool {
	return strings.HasPrefix(p.text[p.i:], word) && p.endsAt(p.i+len(word))
}

// or reads parts with OR between them, up to a closing bracket or the end. It returns nil when there is none.
func (p *parser) or() Node {
	first := p.and()
	if !p.keyword(wordOr) {
		return first
	}
	parts := Or{first}
	for p.keyword(wordOr) {
		start := p.i
		p.mark(p.i+len(wordOr), scan.KindKeyword)
		next := p.and()
		if next == nil || parts[len(parts)-1] == nil {
			p.fail(start, start+len(wordOr), "OR needs something on both sides")
		}
		parts = append(parts, next)
	}
	return parts
}

// and reads parts that stand beside each other.
func (p *parser) and() Node {
	var parts And
	for {
		p.space()
		if p.i == len(p.text) || p.text[p.i] == ')' || p.keyword(wordOr) {
			break
		}
		if !p.keyword(wordAnd) {
			parts = append(parts, p.part())
			continue
		}
		start := p.i
		p.mark(p.i+len(wordAnd), scan.KindKeyword)
		p.space()
		if len(parts) == 0 || p.stops() {
			p.fail(start, start+len(wordAnd), "AND needs something on both sides")
		}
	}
	switch len(parts) {
	case 0:
		return nil
	case 1:
		return parts[0]
	}
	return parts
}

// stops reports whether no part begins here.
func (p *parser) stops() bool {
	return p.i == len(p.text) || p.text[p.i] == ')' || p.keyword(wordOr) || p.keyword(wordAnd)
}

// part reads one part, which may have NOT or a dash before it.
func (p *parser) part() Node {
	if p.depth == maxDepth {
		p.fail(p.i, p.i+1, "This search is nested too deep")
		p.mark(len(p.text), scan.KindText)
		return nil
	}
	p.depth++
	defer func() { p.depth-- }()

	if p.keyword(wordNot) {
		start := p.i
		p.mark(p.i+len(wordNot), scan.KindKeyword)
		p.space()
		if p.stops() {
			p.fail(start, start+len(wordNot), "NOT needs something after it")
			return nil
		}
		return Not{Node: p.part()}
	}
	// A dash alone is text, and so are two, as in --force.
	if next := p.peek(p.i + 1); p.text[p.i] == '-' && next != '-' && (next == '(' || !p.endsAt(p.i+1)) {
		p.mark(p.i+1, scan.KindKeyword)
		return Not{Node: p.atom()}
	}
	return p.atom()
}

func (p *parser) atom() Node {
	switch p.text[p.i] {
	case '(':
		return p.group()
	case '"':
		start := p.i
		text, end := p.quoted()
		if p.peek(end) == ':' {
			p.mark(end, scan.KindKey)
			return p.field(text, start)
		}
		p.markQuoted(end)
		return Text(text)
	case '/':
		if end := p.regexEnd(); end > 0 {
			return p.regex(end)
		}
	}
	start := p.i
	if n := keyEnd(p.text[p.i:]); n > 0 && p.peek(p.i+n) == ':' {
		// A scheme, as in https://, and a path of C++ or Rust, as in std::io, are text.
		if rest := p.text[p.i+n+1:]; !strings.HasPrefix(rest, "//") && !strings.HasPrefix(rest, ":") {
			p.mark(p.i+n, scan.KindKey)
			return p.field(p.text[start:p.i], start)
		}
	}
	p.mark(p.wordEnd(), scan.KindText)
	return Text(p.text[start:p.i])
}

// group reads what stands in brackets.
func (p *parser) group() Node {
	start := p.i
	p.mark(p.i+1, scan.KindPunct)
	inner := p.or()
	p.closeBracket(start)
	if inner == nil {
		p.fail(start, p.i, "There is nothing between these brackets")
	}
	return inner
}

func (p *parser) closeBracket(start int) {
	if p.peek(p.i) != ')' {
		p.fail(start, start+1, "This bracket is not closed")
		return
	}
	p.mark(p.i+1, scan.KindPunct)
}

// keyEnd returns the length of the name that s begins with, as it is written without quotes.
func keyEnd(s string) int {
	for i := range len(s) {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '_', c == '@':
		case i > 0 && (c >= '0' && c <= '9' || c == '.' || c == '-' || c == '/'):
		default:
			return i
		}
	}
	return len(s)
}

// wordEnd returns the index after the word that begins here. A quote inside a word holds spaces together and stays in
// the text, so that a pair copied from a line, as msg="timed out", is found as it is written.
func (p *parser) wordEnd() int {
	i := p.i
	for !p.endsAt(i) {
		if p.text[i] != '"' {
			_, size := utf8.DecodeRuneInString(p.text[i:])
			i += size
			continue
		}
		end := quoteEnd(p.text, i+1)
		if end < 0 {
			p.fail(i, i+1, "This quote is not closed")
			return len(p.text)
		}
		i = end + 1
	}
	return i
}

// quoteEnd returns where the quote stands that closes the text that begins at s[i], and -1 when none does.
func quoteEnd(s string, i int) int {
	for ; i < len(s); i++ {
		switch s[i] {
		case '"':
			return i
		case '\\':
			i++
		}
	}
	return -1
}

// quoted reads the text in quotes that begins here. In it, \" and \\ stand for the second character, and a backslash
// before anything else is a backslash. It returns the index after the closing quote, and marks nothing.
func (p *parser) quoted() (string, int) {
	end := quoteEnd(p.text, p.i+1)
	if end < 0 {
		p.fail(p.i, p.i+1, "This quote is not closed")
		return "", len(p.text)
	}
	return strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(p.text[p.i+1 : end]), end + 1
}

// markQuoted marks a text in quotes that ends before end.
func (p *parser) markQuoted(end int) {
	p.mark(end, scan.KindText)
	if !p.endsAt(end) || p.peek(end) == '(' {
		p.fail(end, end+1, "Put a space after the closing quote")
	}
}

// regexEnd returns the index after the regular expression that begins here, and 0 when it is a path: a regular
// expression ends at its next slash, and a word ends there too.
func (p *parser) regexEnd() int {
	for i := p.i + 1; i < len(p.text); i++ {
		switch p.text[i] {
		case '\\':
			i++
		case '/':
			if i > p.i+1 && p.endsAt(i+1) && p.peek(i+1) != '(' {
				return i + 1
			}
			return 0
		}
	}
	return 0
}

func (p *parser) regex(end int) Node {
	start := p.i
	p.mark(end, scan.KindText)
	expression := p.text[start+1 : end-1]
	if _, err := syntax.Parse(expression, syntax.Perl); err != nil {
		message := "This regular expression is not valid"
		if reason := (*syntax.Error)(nil); errors.As(err, &reason) {
			message += ": " + reason.Code.String()
		}
		p.fail(start, end, message)
	}
	return Regex(expression)
}

// field reads what follows the name of a field, which stands at start: the colon and a value, or several in brackets.
func (p *parser) field(name string, start int) Node {
	p.mark(p.i+1, scan.KindPunct)
	if p.peek(p.i) != '(' {
		return p.value(name, start)
	}
	open := p.i
	p.mark(p.i+1, scan.KindPunct)
	var values Or
	for {
		p.space()
		if p.i == len(p.text) || p.text[p.i] == ')' {
			break
		}
		if len(values) > 0 {
			if !p.keyword(wordOr) {
				p.fail(p.i, p.i+1, "Write OR between these values")
			} else {
				p.mark(p.i+len(wordOr), scan.KindKeyword)
				p.space()
			}
		}
		if p.peek(p.i) == '(' { // brackets in brackets mean nothing here
			p.fail(p.i, p.i+1, "Put a value here")
			p.mark(p.i+1, scan.KindPunct)
			continue
		}
		values = append(values, p.value(name, start))
	}
	p.closeBracket(open)
	switch len(values) {
	case 0:
		p.fail(open, p.i, "There is nothing between these brackets")
		return nil
	case 1:
		return values[0]
	}
	return values
}

// value reads one value of a field, with the operator before it.
func (p *parser) value(name string, start int) Node {
	op := Equal
	for _, o := range [...]Op{GreaterOrEqual, LessOrEqual, Greater, Less} {
		if strings.HasPrefix(p.text[p.i:], o.String()) {
			op = o
			p.mark(p.i+len(o.String()), scan.KindPunct)
			break
		}
	}
	if p.endsAt(p.i) {
		p.fail(start, p.i, "A value is missing here. To find this text, put it in quotes")
		return nil
	}
	from := p.i
	var value string
	glob := false
	if p.text[p.i] == '"' {
		var end int
		value, end = p.quoted()
		p.markQuoted(end)
	} else {
		end := p.wordEnd()
		value = p.text[p.i:end]
		glob = strings.Contains(value, "*") && !strings.Contains(value, `"`)
		p.mark(end, kindOf(name, value))
	}
	switch {
	case name == fieldPattern && op != Equal:
		p.fail(from, p.i, "A pattern can't be more or less than another one")
	case name == fieldPattern:
		return Pattern(value)
	case op != Equal && !canCompare(name, value):
		message := " is not a number, a duration or a size"
		if name == fieldLevel {
			message = " is not a level"
		}
		p.fail(from, p.i, value+message)
	}
	return Field{Name: name, Op: op, Value: value, Glob: glob}
}

func canCompare(name, value string) bool {
	_, kind := scan.Number([]byte(value))
	return kind != scan.KindNone || name == fieldLevel && scan.Level([]byte(value)) != ""
}

func kindOf(name, value string) scan.Kind {
	if name == fieldLevel && scan.Level([]byte(value)) != "" {
		return scan.KindLevel
	}
	if _, kind := scan.Number([]byte(value)); kind != scan.KindNone {
		return kind
	}
	return scan.KindText
}
