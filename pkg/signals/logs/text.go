package logs

import (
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
//   - An escape sequence of colour, ESC [ then digits, semicolons and colons, then m, in at most maxSGRBytes bytes, is
//     kept as data. It is not run: the window's log view reads it as a colour for the text that follows and draws
//     nothing else of it. An agent is not given it: what an agent reads of a log is cleaned of escapes by the code that
//     gives it the log.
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
// A body that the rule does not change is the bytes of the source, and is not copied twice.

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

// sgrLen returns the length of the colour sequence at the start of b, and zero when b does not start with one.
func sgrLen(b []byte) int {
	const introducer = 2 // ESC and [
	if len(b) <= introducer || b[0] != escape || b[1] != '[' {
		return 0
	}
	end := min(len(b), maxSGRBytes)
	for i := introducer; i < end; i++ {
		switch c := b[i]; {
		case c == 'm':
			return i + 1
		case c >= '0' && c <= '9', c == ';', c == ':':
		default:
			return 0
		}
	}
	return 0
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

// appendBody appends src to dst with the body rule applied, and reports whether the rule changed anything. A body that
// it does not change is appended as it is. It allocates only when dst has no room.
func appendBody(dst, src []byte) ([]byte, bool) {
	for i := 0; i < len(src); {
		switch byteClass[src[i]] {
		case classPlain:
			i++
		case classEscape:
			n := sgrLen(src[i:])
			if n == 0 {
				return repairBody(dst, src, i)
			}
			i += n
		case classHigh:
			r, size := utf8.DecodeRune(src[i:])
			if (r == utf8.RuneError && size == 1) || unsafeHigh(r) {
				return repairBody(dst, src, i)
			}
			i += size
		default:
			return repairBody(dst, src, i)
		}
	}
	return append(dst, src...), false
}

// repairBody appends src to dst from the first byte that the rule changes, which is at from, and everything before it
// as it is.
func repairBody(dst, src []byte, from int) ([]byte, bool) {
	dst = append(dst, src[:from]...)
	for i := from; i < len(src); {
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
	return dst, true
}
