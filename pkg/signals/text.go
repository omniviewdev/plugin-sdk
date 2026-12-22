package signals

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// The text rule. Every text that a provider returns and that a person or an agent may read as words is held to one
// rule, whichever kind of text it is: a name, a display name, a label, a message, the text of a source, a unit, an id,
// a cursor. The text is UTF-8, it is within the cap of its kind, and it holds none of:
//
//   - a control character: C0 (U+0000 to U+001F), DEL (U+007F) and C1 (U+0080 to U+009F), so no escape sequence, no
//     line break and no tab;
//   - a format character, Unicode category Cf: the marks, embeddings, overrides and isolates of the bidirectional
//     algorithm, the zero-width characters, the soft hyphen, the byte order mark and the tag characters, none of which
//     is seen and each of which changes what a reader sees or what a parser reads;
//   - a line or a paragraph separator (U+2028, U+2029).
//
// It is the rule of the plain text of a presentation in pkg/resource/v2, so a text of a resource and a text of a signal
// are held to one rule. A space, and a character of any script, is text.
//
// Validate refuses a text that breaks it, by the rule of the kind of the text (RuleDisplay for a display name,
// RuleLabels for a label, and so on), and a builder replaces each such character with U+FFFD and adds CauseUTF8, as it
// does for a byte that is not UTF-8. A refusal and a repair are in the words of this package: neither holds a byte
// that was read.
//
// What the rule leaves out, and who owns the cleaning of each, so that none is left to nobody:
//
//   - The bytes of a log line (the body column of a logs frame) are held to the log body rule (logbody.go), which keeps
//     a tab and the colour sequences of a list. Validate refuses a frame whose body breaks it (RuleLogBody) and the
//     builder repairs to it. The window draws the colours, and an agent receives a log redacted through the host's
//     agentout, which removes them.
//   - The other values of a string column, which include the reason, message and origin columns of an events frame, are
//     text that a person reads and an agent receives, and this package checks their length only. They are rows, and a
//     rule on a row would make a frame refuse for one bad cell. The host's window renders them as text and never as
//     markup, and an agent receives them through agentout, as it does a log line.
//   - The expression and the param values of a recipe are the evaluator's own language, which the host never reads.
//     The evaluator, which is another plugin, owns what it does with them.
//   - The texts of a subject (a route, an address, a part) are a resource's own identity. pkg/resource/v2 holds them to
//     UTF-8 and its caps and to no more, and this package adds the caps of the wire. A frame relies on the host to
//     match the subjects that a frame names against the subjects that the request asked about, so that a subject that
//     a provider made up is refused there.
//   - What the host sends is not held to the rule: a search that a person typed, or the cursor of the previous page,
//     keeps to its length and UTF-8.

// unsafeRune reports whether the text rule refuses the character.
func unsafeRune(r rune) bool {
	if r < utf8.RuneSelf {
		return r < ' ' || r == 0x7f
	}
	return r < 0xa0 || r == '\u2028' || r == '\u2029' || unicode.Is(unicode.Cf, r)
}

// hasUnsafeRune reports whether the text holds a character that the text rule refuses. A byte that is not UTF-8 is
// not one.
func hasUnsafeRune(s string) bool { return strings.ContainsFunc(s, unsafeRune) }

// refuseProviderText returns an Error when the text is not one that a provider may return: it is longer than limit, is
// not UTF-8, or holds a character that the text rule refuses. The length is checked first, so that a text that is far
// too long is not scanned. What names the text in the sentence, which holds no byte of the text.
func refuseProviderText(rule Rule, field, what, text string, limit int) *Error {
	if err := refuseText(rule, field, what, text, limit); err != nil {
		return err
	}
	if hasUnsafeRune(text) {
		return refuse(rule, field, NoRow, what+" has a control or format character")
	}
	return nil
}

// repairText returns s with every byte that does not belong to a valid sequence, and every character that the text
// rule refuses, replaced by U+FFFD: a byte as a range over the string sees it, and a character once.
func repairText(s string) string {
	var out strings.Builder
	out.Grow(len(s) + utf8.UTFMax)
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if (r == utf8.RuneError && size == 1) || unsafeRune(r) {
			out.WriteRune(utf8.RuneError)
		} else {
			out.WriteString(s[i : i+size])
		}
		i += size
	}
	return out.String()
}
