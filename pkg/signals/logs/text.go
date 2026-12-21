package logs

import (
	"slices"
	"unicode"
	"unicode/utf8"
)

// The body rule. A log body is untrusted text that a person reads in a window and that an agent may read, so the reader
// holds every body to one rule where it copies it into a chunk. (The text rule of pkg/signals is for the words of a
// provider, which have no tab and no colour. A log body is data, and it keeps the two things that a log needs.)
//
//   - A body is UTF-8. Each byte that is not part of a character becomes U+FFFD, one for each byte, as the window's
//     encoder replaces it.
//   - A tab is kept.
//   - An escape sequence of colour that has only the parameters of the list below (see sgrLen) is kept as data. It is
//     not run: the window's log view reads it as a colour for the text that follows and draws nothing else of it. An
//     agent is not given it: what an agent reads of a log is cleaned of escapes by the code that gives it the log.
//   - Every other control character (C0, DEL and C1), every other ESC (so a title, a link, a cursor move and a
//     clipboard
//     write are text and not sequences), every format character (Unicode category Cf: the marks, embeddings, overrides
//     and isolates of the bidirectional algorithm, the zero-width characters including the joiner, the soft hyphen, the
//     byte order mark and the tag characters) and the line and paragraph separators become U+FFFD. A joiner that a
//     script
//     or an emoji sequence needs is lost with the rest: a reader that is shown a body that holds invisible characters
//     cannot tell what it says.
//   - A body that the rule changed is flagged (Row.Repaired), and its frame says CauseUTF8, which names every
//     replacement: of a byte, and of a character.
//
// A body that the rule does not change is the bytes of the source, and is not copied twice. The rule is applied where
// a body is made, and nowhere else: by a reader for what a source wrote, and by NewLine for any other text. A body is
// at most MaxLineBytes, and a cut falls between characters and never inside a colour sequence.

// The classes of a byte, for the loop that reads a body byte by byte.
const (
	classPlain   = iota // printable ASCII and tab: kept
	classHigh           // the start or the middle of a character that is not ASCII
	classEscape         // ESC
	classControl        // a C0 control character other than tab, and DEL
)

// byteClass is the class of each byte.
//
//nolint:gochecknoglobals // An immutable table, built once, which the loop that reads a body looks up a byte in.
var byteClass = classTable()

func classTable() [256]uint8 {
	var t [256]uint8
	for b := range t {
		switch {
		case b == '\t', b >= ' ' && b < 0x7f:
			t[b] = classPlain
		case b == escape:
			t[b] = classEscape
		case b >= utf8.RuneSelf:
			t[b] = classHigh
		default:
			t[b] = classControl
		}
	}
	return t
}

// controlLimit is the first character after the C1 controls, which U+0080 to U+009F are.
const controlLimit = 0xa0

// formatFloor is the first character that can be a format character: the soft hyphen, U+00AD.
const formatFloor = 0xad

// unsafeHigh reports whether a character that is not ASCII is one that the rule replaces.
func unsafeHigh(r rune) bool {
	if r < controlLimit {
		return true
	}
	if r < formatFloor {
		return false
	}
	return r == '\u2028' || r == '\u2029' || unicode.Is(unicode.Cf, r)
}

// The colour sequences that a body keeps are the ones that only colour and weight text: ESC [, up to sixteen
// parameters of at most three digits each (an empty parameter is 0), separated by semicolons, and m, in at most
// maxSGRBytes bytes. The parameters that it may hold are
//
//	0 (reset), 1 (bold), 2 (faint), 3 (italic), 4 (underline), 22, 23, 24 (those off),
//	30-37, 39, 90-97 (foreground), 40-47, 49, 100-107 (background),
//	and the extended colours 38;5;n, 48;5;n, 38;2;r;g;b and 48;2;r;g;b, with n, r, g and b at most 255.
//
// A sequence that has any other parameter (blink, reverse, conceal, strike, a font, a frame, and the rest) is not kept
// whole: its escape is replaced like any other, and the rest of it is text. A colon is not read: a sequence that has
// one is not kept either.
const (
	maxSGRParams = 16
	maxSGRDigits = 3
	maxColour    = 255
)

// sgrLen returns the length of the colour sequence at the start of b, and zero when b does not start with one that the
// body rule keeps.
func sgrLen(b []byte) int {
	const introducer = 2 // ESC and [
	if len(b) <= introducer || b[0] != escape || b[1] != '[' {
		return 0
	}
	var params [maxSGRParams]int
	var n, current, digits int
	end := min(len(b), maxSGRBytes)
	for i := introducer; i < end; i++ {
		switch c := b[i]; {
		case c >= '0' && c <= '9':
			if digits == maxSGRDigits {
				return 0
			}
			current = current*10 + int(c-'0') //nolint:mnd // Decimal digits.
			digits++
		case c == ';' || c == 'm':
			if n == maxSGRParams {
				return 0
			}
			params[n] = current
			n++
			current, digits = 0, 0
			if c == 'm' {
				if sgrParamsAllowed(params[:n]) {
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

// sgrParamsAllowed reports whether every parameter of a colour sequence is one of the list.
func sgrParamsAllowed(params []int) bool {
	for i := 0; i < len(params); {
		switch p := params[i]; {
		case p == 38 || p == 48:
			n := extendedColourLen(params[i+1:])
			if n == 0 {
				return false
			}
			i += 1 + n
		case plainColour(p):
			i++
		default:
			return false
		}
	}
	return true
}

// extendedColourLen returns how many parameters the arguments of an extended colour take: 2 for 5;n and 4 for 2;r;g;b,
// and zero when what follows is neither.
//
//nolint:mnd // 5;n is two parameters and 2;r;g;b is four.
func extendedColourLen(args []int) int {
	switch {
	case len(args) >= 2 && args[0] == 5 && args[1] <= maxColour:
		return 2
	case len(args) >= 4 && args[0] == 2 && args[1] <= maxColour && args[2] <= maxColour && args[3] <= maxColour:
		return 4
	}
	return 0
}

// plainColour reports whether p is a parameter of the list that stands alone.
//
//nolint:mnd // The parameters of the list.
func plainColour(p int) bool {
	switch {
	case p >= 0 && p <= 4, p >= 22 && p <= 24, p >= 30 && p <= 37, p == 39, p >= 40 && p <= 47, p == 49,
		p >= 90 && p <= 97, p >= 100 && p <= 107:
		return true
	}
	return false
}

// splitBody returns where to cut a body, which the rule has been applied to and which is longer than limit: between
// characters, as splitAt, and not inside a colour sequence, which is cut before it, so that each row keeps the
// sequences
// that it holds whole. The limit is at least maxSGRBytes, so that a sequence always fits a row.
func splitBody(b []byte, limit int) int {
	n := splitAt(b, limit)
	for i := n - 1; i > 0 && i > n-maxSGRBytes; i-- {
		if b[i] != escape {
			continue
		}
		if length := sgrLen(b[i:]); length > 0 && i+length > n {
			return i
		}
		break
	}
	return n
}

// firstChange returns the offset of the first byte of src that the rule changes, and len(src) when it changes none.
// It copies nothing.
func firstChange(src []byte) int {
	for i := 0; i < len(src); {
		switch byteClass[src[i]] {
		case classPlain:
			i++
		case classEscape:
			n := sgrLen(src[i:])
			if n == 0 {
				return i
			}
			i += n
		case classHigh:
			r, size := utf8.DecodeRune(src[i:])
			if (r == utf8.RuneError && size == 1) || unsafeHigh(r) {
				return i
			}
			i += size
		default:
			return i
		}
	}
	return len(src)
}

// appendRepaired appends src from the offset from, the first byte that the rule changes, with the rule applied, to dst,
// until what it has appended is at least budget bytes or src is at its end, and returns dst and the offset in src that
// it has read to. It stops between a character, or a colour sequence, and the next, so that what is read is whole, and
// the most that it appends past the budget is one colour sequence. The bytes of src before from are for the caller to
// append.
func appendRepaired(dst, src []byte, from, budget int) ([]byte, int) {
	limit := len(dst) + budget
	i := from
	for i < len(src) && len(dst) < limit {
		switch byteClass[src[i]] {
		case classPlain:
			dst = append(dst, src[i])
			i++
		case classEscape:
			if n := sgrLen(src[i:]); n > 0 {
				dst = append(dst, src[i:i+n]...)
				i += n
				continue
			}
			dst = utf8.AppendRune(dst, utf8.RuneError)
			i++
		case classHigh:
			r, size := utf8.DecodeRune(src[i:])
			if (r == utf8.RuneError && size == 1) || unsafeHigh(r) {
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

// capBody makes a body of text that the SDK did not read from a source's stream (NewLine): a copy of it with the body
// rule applied and at most limit bytes, cut between characters and sequences. It is the choke point of such text: it
// reports whether the rule changed it, and whether it was cut. What it holds is bounded by the limit and not by the
// text: the text is cut to the limit before the rule, and the rule is applied only until the body is past the limit,
// which a text that the rule makes three times longer does not get to the end of.
func capBody(text []byte, limit int) ([]byte, bool, bool) {
	var cut bool
	if len(text) > limit {
		text, cut = text[:splitBody(text, limit)], true
	}
	from := firstChange(text)
	if from == len(text) {
		return slices.Clone(text), false, cut
	}
	body := append(make([]byte, 0, from+utf8.UTFMax), text[:from]...)
	body, _ = appendRepaired(body, text, from, limit+1-len(body))
	if len(body) > limit {
		body, cut = body[:splitBody(body, limit)], true
	}
	return body, true, cut
}
