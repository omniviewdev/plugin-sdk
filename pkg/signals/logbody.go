package signals

import (
	"slices"
	"unicode"
	"unicode/utf8"
)

// The log body rule. The body of a log line is untrusted text that a person reads in a window and that an agent may be
// given, and it is held to one rule, which the SDK that makes a body repairs it to and which Validate refuses a frame
// for. Both are this file: the one function that reads a body (LogBodyChange) says where the rule is broken, the
// cleaner (AppendLogBodyRepaired, CapLogBody) replaces what it names, and so whatever the cleaner makes, Validate
// accepts. Everything that makes a body, in a plugin or in the host, goes through it, and a frame that a plugin made by
// hand is checked against it where the host admits it.
//
//   - A body is UTF-8. Each byte that is not part of a character becomes U+FFFD, one for each byte.
//   - A tab is kept.
//   - A colour sequence is kept as data, if it is one of the list (see logSGRLen): ESC [, up to sixteen parameters
//     of at most three digits (an empty parameter is 0), separated by semicolons, and m, in at most MaxLogSGRBytes
//     bytes. The parameters are 0 (reset), 1, 2, 3, 4, 22, 23, 24, the colours 30-37, 39, 90-97 (foreground) and
//     40-47, 49, 100-107 (background), and the extended colours 38;5;n, 48;5;n, 38;2;r;g;b and 48;2;r;g;b, with n,
//     r, g and b at most 255. It is not run: the window's log view reads it as the colour of the text that follows,
//     and an agent is given a log with every escape removed. A colon is not read: a sequence that has one is refused.
//   - Every other control character (C0, DEL and C1), every other ESC (so a title, a link, a cursor move, a clipboard
//     write, and a colour sequence of a parameter that is not of the list, which is blink, reverse, conceal and the
//     rest, are text and not sequences), every format character (Unicode category Cf: the marks, embeddings, overrides
//     and isolates of the bidirectional algorithm, the zero-width characters including the joiner, the soft hyphen, the
//     byte order mark and the tag characters) and the line and paragraph separators become U+FFFD. A joiner that a
//     script or an emoji sequence needs is lost with the rest: a reader that is shown a body that holds invisible
//     characters cannot tell what it says.
//
// A body that the rule does not change is the bytes of the source.

// MaxLogSGRBytes is the longest colour sequence that a log body keeps, the introducer and the final byte included.
const MaxLogSGRBytes = 32

const logEscape = 0x1b

// The classes of a byte, for the loop that reads a body byte by byte.
const (
	logPlain   = iota // printable ASCII and tab: kept
	logHigh           // the start or the middle of a character that is not ASCII
	logEsc            // ESC
	logControl        // a C0 control character other than tab, and DEL
)

// logByteClass is the class of each byte.
//
//nolint:gochecknoglobals // An immutable table, built once, which the loop that reads a body looks up a byte in.
var logByteClass = logClassTable()

func logClassTable() [256]uint8 {
	var t [256]uint8
	for b := range t {
		switch {
		case b == '\t', b >= ' ' && b < 0x7f:
			t[b] = logPlain
		case b == logEscape:
			t[b] = logEsc
		case b >= utf8.RuneSelf:
			t[b] = logHigh
		default:
			t[b] = logControl
		}
	}
	return t
}

const (
	// logControlLimit is the first character after the C1 controls, which U+0080 to U+009F are.
	logControlLimit = 0xa0
	// logFormatFloor is the first character that can be a format character: the soft hyphen, U+00AD.
	logFormatFloor = 0xad

	maxLogSGRParams = 16
	maxLogSGRDigits = 3
	maxLogColour    = 255
)

// logUnsafeHigh reports whether a character that is not ASCII is one that the rule replaces.
func logUnsafeHigh(r rune) bool {
	if r < logControlLimit {
		return true
	}
	if r < logFormatFloor {
		return false
	}
	return r == '\u2028' || r == '\u2029' || unicode.Is(unicode.Cf, r)
}

// logSGRLen returns the length of the colour sequence at the start of b, and zero when b does not start with one that
// the body rule keeps.
func logSGRLen(b []byte) int {
	const introducer = 2 // ESC and [
	if len(b) <= introducer || b[0] != logEscape || b[1] != '[' {
		return 0
	}
	var params [maxLogSGRParams]int
	var n, current, digits int
	end := min(len(b), MaxLogSGRBytes)
	for i := introducer; i < end; i++ {
		switch c := b[i]; {
		case c >= '0' && c <= '9':
			if digits == maxLogSGRDigits {
				return 0
			}
			current = current*10 + int(c-'0') //nolint:mnd // Decimal digits.
			digits++
		case c == ';' || c == 'm':
			if n == maxLogSGRParams {
				return 0
			}
			params[n] = current
			n++
			current, digits = 0, 0
			if c == 'm' {
				if logSGRParamsAllowed(params[:n]) {
					return i + 1
				}
				return 0
			}
		default:
			return 0
		}
	}
	return 0
}

// logSGRParamsAllowed reports whether every parameter of a colour sequence is one of the list.
func logSGRParamsAllowed(params []int) bool {
	for i := 0; i < len(params); {
		switch p := params[i]; {
		case p == 38 || p == 48:
			n := logExtendedColourLen(params[i+1:])
			if n == 0 {
				return false
			}
			i += 1 + n
		case logPlainColour(p):
			i++
		default:
			return false
		}
	}
	return true
}

// logExtendedColourLen returns how many parameters the arguments of an extended colour take: 2 for 5;n and 4 for
// 2;r;g;b, and zero when what follows is neither.
//
//nolint:mnd // 5;n is two parameters and 2;r;g;b is four.
func logExtendedColourLen(args []int) int {
	switch {
	case len(args) >= 2 && args[0] == 5 && args[1] <= maxLogColour:
		return 2
	case len(args) >= 4 && args[0] == 2 && args[1] <= maxLogColour && args[2] <= maxLogColour && args[3] <= maxLogColour:
		return 4
	}
	return 0
}

// logPlainColour reports whether p is a parameter of the list that stands alone.
//
//nolint:mnd // The parameters of the list.
func logPlainColour(p int) bool {
	switch {
	case p >= 0 && p <= 4, p >= 22 && p <= 24, p >= 30 && p <= 37, p == 39, p >= 40 && p <= 47, p == 49,
		p >= 90 && p <= 97, p >= 100 && p <= 107:
		return true
	}
	return false
}

// LogBodyChange returns the offset of the first byte of the body that the log body rule changes, and len(body) when the
// body keeps it. It reads the body once and copies nothing. It is the one place that says what the rule is: Validate
// refuses a body for which it returns less than the length, and the cleaners replace from the offset that it gives.
func LogBodyChange(body []byte) int {
	for i := 0; i < len(body); {
		switch logByteClass[body[i]] {
		case logPlain:
			i++
			i += plainBody(body[i:])
		case logEsc:
			n := logSGRLen(body[i:])
			if n == 0 {
				return i
			}
			i += n
		case logHigh:
			r, size := utf8.DecodeRune(body[i:])
			if (r == utf8.RuneError && size == 1) || logUnsafeHigh(r) {
				return i
			}
			i += size
		default:
			return i
		}
	}
	return len(body)
}

// AppendLogBodyRepaired appends src from the offset from, which is where LogBodyChange says the rule changes it, with
// the rule applied, to dst, until what it has appended is at least budget bytes or src is at its end. It returns dst
// and the offset in src that it has read to. It stops between a character, or a colour sequence, and the next, so that
// what is read is whole, and the most that it appends past the budget is one colour sequence. The bytes of src before
// from are for the caller to append. What it appends is accepted by LogBodyChange. A byte of src makes at most three
// bytes, so that the room that src needs is at most three times what is left of it.
func AppendLogBodyRepaired(dst, src []byte, from, budget int) ([]byte, int) {
	limit := len(dst) + budget
	i := from
	for i < len(src) && len(dst) < limit {
		switch logByteClass[src[i]] {
		case logPlain:
			dst = append(dst, src[i])
			i++
		case logEsc:
			if n := logSGRLen(src[i:]); n > 0 {
				dst = append(dst, src[i:i+n]...)
				i += n
				continue
			}
			dst = utf8.AppendRune(dst, utf8.RuneError)
			i++
		case logHigh:
			r, size := utf8.DecodeRune(src[i:])
			if (r == utf8.RuneError && size == 1) || logUnsafeHigh(r) {
				dst = utf8.AppendRune(dst, utf8.RuneError)
			} else {
				dst = append(dst, src[i:i+size]...)
			}
			i += size
		default:
			dst = utf8.AppendRune(dst, utf8.RuneError)
			i++
		}
	}
	return dst, i
}

// LogBodySplit returns where to cut a body that is longer than limit: at limit, or before the character that limit
// falls in, and not inside a colour sequence, which is cut before it, so that each part keeps the sequences that it
// holds whole. It reads at most MaxLogSGRBytes bytes before the cut and as many after it. limit is at least
// MaxLogSGRBytes, so that a sequence always fits a part; a body that is shorter than limit is for the caller to see.
func LogBodySplit(b []byte, limit int) int {
	n := logSplitAt(b, limit)
	for i := n - 1; i > 0 && i > n-MaxLogSGRBytes; i-- {
		if b[i] != logEscape {
			continue
		}
		if length := logSGRLen(b[i:]); length > 0 && i+length > n {
			return i
		}
		break
	}
	return n
}

// logSplitAt returns where to cut b, which is longer than limit, so that no more than limit bytes are kept and a
// character is not cut in two: limit, or the start of the character that limit falls in. Bytes that are not a
// character are cut where limit falls.
func logSplitAt(b []byte, limit int) int {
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

// CapLogBody makes a body of text that was not read as a source's stream: a copy of it with the rule applied and at
// most limit bytes, cut between characters and sequences. It reports whether the rule changed the text, and whether
// it was cut. What it holds is bounded by the limit and not by the text: the text is cut to the limit before the
// rule, and the rule is applied only until the body is past the limit, which a text that the rule makes three times
// longer does not get to the end of.
func CapLogBody(text []byte, limit int) ([]byte, bool, bool) {
	var cut bool
	if len(text) > limit {
		text, cut = text[:LogBodySplit(text, limit)], true
	}
	from := LogBodyChange(text)
	if from == len(text) {
		return slices.Clone(text), false, cut
	}
	body := append(make([]byte, 0, from+utf8.UTFMax), text[:from]...)
	body, _ = AppendLogBodyRepaired(body, text, from, limit+1-len(body))
	if len(body) > limit {
		body, cut = body[:LogBodySplit(body, limit)], true
	}
	return body, true, cut
}
