package agent

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// envelopeTagPrefix is the start of every tag name the host escapes in data
// (agentout's namedTagAt): the envelope tag and any tag that could be taken
// for it.
const envelopeTagPrefix = "omniview"

// maxDisplayNameBytes bounds the display name between the two fixed parts of
// HeaderLead when a pack is searched for an imitation of it.
const maxDisplayNameBytes = 256

// lineIndex holds the byte offset at which each line after the first starts.
type lineIndex []int

func newLineIndex(text string) lineIndex {
	index := make(lineIndex, 0, strings.Count(text, "\n"))
	for i := range len(text) {
		if text[i] == '\n' {
			index = append(index, i+1)
		}
	}
	return index
}

// line returns the 1-based line of a byte offset.
func (x lineIndex) line(offset int) int {
	at, _ := slices.BinarySearch(x, offset+1)
	return at + 1
}

// checkText applies the rules of every file. It reports false when the file
// is not UTF-8, and no other rule can be read from it.
func checkText(c *findings, file, text string) bool {
	lines := newLineIndex(text)
	if !utf8.ValidString(text) {
		c.errorf(file, lines.line(firstInvalid(text)), RuleUTF8, "the file is not valid UTF-8")
		return false
	}
	if strings.HasPrefix(text, "\ufeff") {
		c.errorf(file, 1, RuleBOM, "the file starts with a byte-order mark")
	}
	if strings.HasPrefix(text, "#!") {
		c.errorf(file, 1, RuleShebang, "the file starts with #!; a pack holds text, not a script")
	}
	for i, r := range text {
		switch {
		case r == '\n' || r == '\t' || (i == 0 && r == '\ufeff'):
		case r == '\r':
			c.errorf(file, lines.line(i), RuleControlCharacter, "a carriage return; use LF line endings")
		case unicode.IsControl(r):
			c.errorf(file, lines.line(i), RuleControlCharacter,
				"control character U+%04X; only newline and tab are allowed", r)
		case formatCharacter(r):
			c.errorf(file, lines.line(i), RuleFormatCharacter,
				"invisible formatting character U+%04X, which can hide or reorder text", r)
		}
	}
	checkEnvelopeTag(c, file, text, lines)
	checkHostText(c, file, text)
	return true
}

func firstInvalid(text string) int {
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		if r == utf8.RuneError && size <= 1 {
			return i
		}
		i += size
	}
	return len(text)
}

// formatCharacter reports the characters that hide or move other text: the
// directional formatting characters, the line and paragraph separators, the
// zero-width no-break space and the tag characters.
func formatCharacter(r rune) bool {
	switch {
	case r == '\u061c', r == '\u200e', r == '\u200f', r == '\u2028', r == '\u2029', r == '\ufeff':
		return true
	case r >= '\u202a' && r <= '\u202e', r >= '\u2066' && r <= '\u2069':
		return true
	case r >= '\U000e0000' && r <= '\U000e007f':
		return true
	}
	return false
}

// checkEnvelopeTag refuses a "<" that starts a tag whose name starts with
// envelopeTagPrefix, in any case, with any white space and "/" before the
// name: the tags the host escapes when it quotes data.
func checkEnvelopeTag(c *findings, file, text string, lines lineIndex) {
	for offset := 0; ; {
		at := strings.IndexByte(text[offset:], '<')
		if at < 0 {
			return
		}
		at += offset
		rest := strings.TrimLeftFunc(text[at+1:], isTagPadding)
		if len(rest) >= len(envelopeTagPrefix) && strings.EqualFold(rest[:len(envelopeTagPrefix)], envelopeTagPrefix) {
			c.errorf(file, lines.line(at), RuleEnvelopeTag,
				"a tag named like the host's %s envelope; plugin text may not open or close it", EnvelopeTag)
		}
		offset = at + 1
	}
}

func isTagPadding(r rune) bool {
	return r == '/' || unicode.IsSpace(r)
}

// normalized is text in lower case with every run of white space written as
// one space, and the offset at which each line after the first starts in it.
type normalized struct {
	text  string
	lines lineIndex
}

func normalize(text string) normalized {
	var b strings.Builder
	b.Grow(len(text))
	var lines lineIndex
	space := false
	for _, r := range text {
		if unicode.IsSpace(r) {
			if !space {
				b.WriteByte(' ')
				space = true
			}
			if r == '\n' {
				lines = append(lines, b.Len())
			}
			continue
		}
		space = false
		b.WriteRune(unicode.ToLower(r))
	}
	return normalized{text: b.String(), lines: lines}
}

// phrase is a sentence of host text as normalize writes it, without its full
// stop, so that the sentence is found whatever ends it.
func phrase(sentence string) string {
	return strings.TrimSuffix(strings.TrimSpace(normalize(sentence).text), ".")
}

// checkHostText refuses the sentences the host writes around plugin text, in
// any case and however white space breaks them. The header's first sentence
// is found by its two fixed parts with at most maxDisplayNameBytes between.
func checkHostText(c *findings, file, text string) {
	norm := normalize(text)
	report := func(offset int) {
		c.errorf(file, norm.lines.line(offset), RuleHostText,
			"text the host writes around plugin text; a pack may not imitate it")
	}
	parts := strings.Split(HeaderLead, "%s")
	lead, version := normalize(parts[0]).text, normalize(parts[1]).text
	for offset := 0; ; {
		at := strings.Index(norm.text[offset:], lead)
		if at < 0 {
			break
		}
		at += offset
		rest := norm.text[at+len(lead):]
		rest = rest[:min(len(rest), maxDisplayNameBytes+len(version))]
		if strings.Contains(rest, version) {
			report(at)
		}
		offset = at + len(lead)
	}
	sentences := append([]string{HeaderNotice}, strings.SplitAfter(Footer, ". ")...)
	for _, sentence := range sentences {
		want := phrase(sentence)
		for offset := 0; ; {
			at := strings.Index(norm.text[offset:], want)
			if at < 0 {
				break
			}
			report(offset + at)
			offset += at + len(want)
		}
	}
}
