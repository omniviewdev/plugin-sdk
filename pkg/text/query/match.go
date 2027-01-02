package query

import (
	"bytes"
	"regexp"
	"regexp/syntax"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/omniviewdev/plugin-sdk/pkg/text/scan"
)

// Options say how the texts and the regular expressions of a search are found. By default they are found in any case
// and inside words. They do not touch the fields, whose values are compared as they are.
//
// WholeWords finds a text only where no letter, digit or underscore stands right beside one of its own, and a regular
// expression only where none stands right beside the match.
type Options struct {
	MatchCase  bool
	WholeWords bool
}

// Matcher tests lines against one search. It is safe for concurrent use, and it allocates nothing of its own but for a
// rare line, such as one that is a single letter over and over. Go's regexp now and then does.
type Matcher struct{ root clause }

// verdict is what a clause says of a line. maybe is the answer while the fields of the line are not known.
type verdict int8

const (
	no    verdict = -1
	maybe verdict = 0
	yes   verdict = 1
)

func say(ok bool) verdict {
	if ok {
		return yes
	}
	return no
}

// clause tests one line. r is nil when the line has not been scanned.
type clause interface {
	test(line []byte, r *scan.Record, keys *scan.Keys) verdict
}

// Compile makes the Matcher of a tree, where nil is the empty search. It fails only for a tree that Parse did not make,
// when a regular expression or a value to compare with is not valid.
func Compile(root Node, options Options) (*Matcher, error) {
	c, err := compile(root, options)
	if err != nil {
		return nil, err
	}
	return &Matcher{root: c}, nil
}

// Match reports whether the line matches. r is what Scan found in it, and keys names the fields of r.
func (m *Matcher) Match(line []byte, r *scan.Record, keys *scan.Keys) bool {
	return m.root.test(line, r, keys) == yes
}

// MayMatch reports whether the line can match, by its text alone. It is much quicker than to scan the line, and it says
// no only when Match would.
func (m *Matcher) MayMatch(line []byte) bool {
	const esc = 0x1b
	// A color code may stand in the middle of a text that is searched for.
	return bytes.IndexByte(line, esc) >= 0 || m.root.test(line, nil, nil) != no
}

func compile(n Node, options Options) (clause, error) {
	switch n := n.(type) {
	case nil:
		return allOf(nil), nil
	case And:
		parts, err := compileAll(n, options)
		return allOf(parts), err
	case Or:
		parts, err := compileAll(n, options)
		return anyOf(parts), err
	case Not:
		part, err := compile(n.Node, options)
		return noneOf{part}, err
	case Text:
		return compileText(string(n), options)
	case Regex:
		return compileRegex(string(n), options)
	case Pattern:
		return messageClause(pieces(string(n), "<_>")), nil
	case Field:
		return compileField(n)
	}
	return nil, &Error{At: scan.Range{Start: 0, End: 0}, Message: "This is no part of a search"}
}

func compileAll(nodes []Node, options Options) ([]clause, error) {
	parts := make([]clause, len(nodes))
	for i, n := range nodes {
		part, err := compile(n, options)
		if err != nil {
			return nil, err
		}
		parts[i] = part
	}
	return parts, nil
}

type (
	allOf  []clause
	anyOf  []clause
	noneOf struct{ clause }
)

func (c allOf) test(line []byte, r *scan.Record, keys *scan.Keys) verdict {
	least := yes
	for _, part := range c {
		if least = min(least, part.test(line, r, keys)); least == no {
			break
		}
	}
	return least
}

func (c anyOf) test(line []byte, r *scan.Record, keys *scan.Keys) verdict {
	most := no
	for _, part := range c {
		if most = max(most, part.test(line, r, keys)); most == yes {
			break
		}
	}
	return most
}

func (c noneOf) test(line []byte, r *scan.Record, keys *scan.Keys) verdict {
	return -c.clause.test(line, r, keys)
}

// textClause finds a text in the line. The line must hold needle and folded, which are quick to find, and match the
// expression, each where there is one.
type textClause struct {
	needle     []byte
	folded     *foldedText
	expression *regexp.Regexp
}

func (c *textClause) test(line []byte, r *scan.Record, _ *scan.Keys) verdict {
	if r != nil {
		line = r.Readable(line)
	}
	if c.folded != nil && !c.folded.in(line) || !bytes.Contains(line, c.needle) {
		return no
	}
	return say(c.expression == nil || c.expression.Match(line))
}

func compileText(text string, options Options) (clause, error) {
	c := &textClause{needle: nil, folded: nil, expression: nil}
	expression := ""
	switch {
	case options.MatchCase || text == "":
		c.needle = []byte(text)
	case isASCII(text):
		c.folded = newFoldedText(text)
	default:
		expression = regexp.QuoteMeta(text)
	}
	if options.WholeWords {
		expression = wholeWords(text)
	}
	if expression == "" {
		return c, nil
	}
	if !options.MatchCase {
		expression = "(?i)" + expression
	}
	var err error
	c.expression, err = regexp.Compile(expression)
	return c, err
}

// The expressions for what stands on both sides of a whole word. \b knows only the letters of ASCII.
const (
	beforeWord = `(?:^|[^\pL\pN_])`
	afterWord  = `(?:$|[^\pL\pN_])`
)

// wholeWords returns the expression that finds the text as Options.WholeWords says.
func wholeWords(text string) string {
	expression := regexp.QuoteMeta(text)
	if first, _ := utf8.DecodeRuneInString(text); inWord(first) {
		expression = beforeWord + expression
	}
	if last, _ := utf8.DecodeLastRuneInString(text); inWord(last) {
		expression += afterWord
	}
	return expression
}

func inWord(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r)
}

func compileRegex(expression string, options Options) (clause, error) {
	if !options.MatchCase {
		expression = "(?i)" + expression
	}
	if options.WholeWords {
		tree, err := syntax.Parse(expression, syntax.Perl)
		if err != nil {
			return nil, err
		}
		// It is printed anew, because a \Q that nothing ends would quote what follows it.
		expression = beforeWord + "(?:" + tree.String() + ")" + afterWord
	}
	re, err := regexp.Compile(expression)
	return &textClause{needle: nil, folded: nil, expression: re}, err
}

func isASCII(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return r >= utf8.RuneSelf }) < 0
}

// The two characters outside ASCII that are a letter of ASCII in another case, as unicode.SimpleFold has it.
const (
	longS  = "\u017f"
	kelvin = "\u212a"
)

// foldedText is a text in ASCII that is found in any case.
type foldedText struct {
	low []byte // the text in lower case
	// rare is where the letter stands that logs hold least of. A line is searched for that one first.
	rare int
	// others are the characters outside ASCII that are one of the letters of the text.
	others [][]byte
}

func newFoldedText(text string) *foldedText {
	const letters = "etaoinsrhldcumfpgwybvkxjqz" // from the most common one to the least
	t := &foldedText{low: []byte(strings.ToLower(text)), rare: 0, others: nil}
	for i, c := range t.low {
		if strings.IndexByte(letters, c) > strings.IndexByte(letters, t.low[t.rare]) {
			t.rare = i
		}
	}
	if bytes.IndexByte(t.low, 's') >= 0 {
		t.others = append(t.others, []byte(longS))
	}
	if bytes.IndexByte(t.low, 'k') >= 0 {
		t.others = append(t.others, []byte(kelvin))
	}
	return t
}

// in reports whether b holds the text, which is not empty.
func (t *foldedText) in(b []byte) bool {
	low := t.low[t.rare]
	up := low
	// The next place of the rare letter in each case, from the place that is looked at. len(b) is none.
	nextLow, nextUp := next(b, 0, low), len(b)
	if low >= 'a' && low <= 'z' {
		up = low - 'a' + 'A'
		nextUp = next(b, 0, up)
	}
	const enough = 8 // how often a byte is compared before it is cheaper to fold the line
	for left := enough * len(b); ; {
		i := min(nextLow, nextUp)
		start := i - t.rare
		if start+len(t.low) > len(b) {
			break
		}
		if start >= 0 {
			n := commonStart(b[start:], t.low)
			if n == len(t.low) {
				return true
			}
			if left -= n; left < 0 { // a text that repeats itself, in a line that does too
				return t.inFolded(b)
			}
		}
		if nextLow == i {
			nextLow = next(b, i+1, low)
		} else {
			nextUp = next(b, i+1, up)
		}
	}
	for _, other := range t.others {
		if bytes.Contains(b, other) {
			return t.inFolded(b)
		}
	}
	return false
}

// inFolded is in by way of a copy of b in lower case. Its time grows with the length of b alone.
func (t *foldedText) inFolded(b []byte) bool {
	folded := make([]byte, 0, len(b))
	for i := 0; i < len(b); {
		switch rest := b[i:]; {
		case bytes.HasPrefix(rest, []byte(longS)):
			folded = append(folded, 's')
			i += len(longS)
		case bytes.HasPrefix(rest, []byte(kelvin)):
			folded = append(folded, 'k')
			i += len(kelvin)
		default:
			folded = append(folded, lower(b[i]))
			i++
		}
	}
	return bytes.Contains(folded, t.low)
}

func next(b []byte, from int, c byte) int {
	if i := bytes.IndexByte(b[from:], c); i >= 0 {
		return from + i
	}
	return len(b)
}

// commonStart returns how many bytes b and low, which is no longer, have in common at their start, in any case of b.
func commonStart(b, low []byte) int {
	for i, c := range low {
		if lower(b[i]) != c {
			return i
		}
	}
	return len(low)
}

func lower(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		c += 'a' - 'A'
	}
	return c
}

func compileField(n Field) (clause, error) {
	value, kind := scan.Number([]byte(n.Value))
	if n.Name == fieldLevel {
		if step := scan.Level([]byte(n.Value)); step != "" {
			return levelClause{op: n.Op, rank: step.Rank()}, nil
		}
		if n.Value == "*" && n.Glob {
			return anyOf{levelClause{op: Greater, rank: 0}, &fieldClause{name: n.Name, glob: pieces("*", "*")}}, nil
		}
	}
	c := &fieldClause{name: n.Name, op: n.Op, value: n.Value, glob: nil, number: value, kind: kind}
	if n.Glob {
		c.glob = pieces(n.Value, "*")
	}
	if n.Op != Equal && kind == scan.KindNone {
		return nil, &Error{At: scan.Range{Start: 0, End: 0}, Message: n.Value + " is not a number, a duration or a size"}
	}
	return c, nil
}

// levelClause compares the level of the line. A line that states none is neither more nor less than any.
type levelClause struct {
	op   Op
	rank int
}

func (c levelClause) test(_ []byte, r *scan.Record, _ *scan.Keys) verdict {
	if r == nil {
		return maybe
	}
	rank := r.Level.Rank()
	return say(rank > 0 && holds(c.op, float64(rank), float64(c.rank)))
}

func holds(op Op, a, b float64) bool {
	switch op {
	case Greater:
		return a > b
	case GreaterOrEqual:
		return a >= b
	case Less:
		return a < b
	case LessOrEqual:
		return a <= b
	case Equal:
	}
	return a == b
}

// fieldClause tests the values of one field.
type fieldClause struct {
	name   string
	op     Op
	value  string
	glob   [][]byte
	number float64
	kind   scan.Kind
}

func (c *fieldClause) test(line []byte, r *scan.Record, keys *scan.Keys) verdict {
	if r == nil {
		return maybe
	}
	id, ok := keys.Lookup(c.name)
	if !ok {
		return no
	}
	for i := range r.Fields {
		if f := &r.Fields[i]; f.Key == id && c.holds(r.Bytes(line, f.Value)) {
			return yes
		}
	}
	return no
}

func (c *fieldClause) holds(value []byte) bool {
	if c.glob != nil {
		return matchPieces(value, c.glob)
	}
	if c.op == Equal {
		return string(value) == c.value
	}
	number, kind := scan.Number(value)
	// A size without a unit is a number of bytes. A duration without one could be anything.
	same := kind == c.kind || kind == scan.KindNumber && c.kind == scan.KindSize ||
		kind == scan.KindSize && c.kind == scan.KindNumber
	return same && holds(c.op, number, c.number)
}

// messageClause tests the message of the line against the pieces of a pattern.
type messageClause [][]byte

func (c messageClause) test(line []byte, r *scan.Record, _ *scan.Keys) verdict {
	if r == nil {
		return maybe
	}
	return say(matchPieces(r.Bytes(line, r.Message), c))
}

// pieces cuts a text at each place that stands for any text.
func pieces(text, hole string) [][]byte {
	var out [][]byte
	for _, piece := range strings.Split(text, hole) {
		out = append(out, []byte(piece))
	}
	return out
}

// matchPieces reports whether b is the pieces in order, with any text between them.
func matchPieces(b []byte, pieces [][]byte) bool {
	first, last := pieces[0], pieces[len(pieces)-1]
	if len(pieces) == 1 {
		return bytes.Equal(b, first)
	}
	if len(b) < len(first)+len(last) || !bytes.HasPrefix(b, first) || !bytes.HasSuffix(b, last) {
		return false
	}
	b = b[len(first) : len(b)-len(last)]
	for _, piece := range pieces[1 : len(pieces)-1] {
		i := bytes.Index(b, piece)
		if i < 0 {
			return false
		}
		b = b[i+len(piece):]
	}
	return true
}
