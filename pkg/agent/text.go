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
// breaks a character rule (UTF-8, a byte-order mark, a control or invisible
// character): such a file is not decoded, so that no YAML feature can hide
// behind a refused character.
func checkText(c *findings, file, text string) bool {
	lines := newLineIndex(text)
	if !utf8.ValidString(text) {
		c.errorf(file, lines.line(firstInvalid(text)), RuleUTF8, "the file is not valid UTF-8")
		return false
	}
	bom := strings.HasPrefix(text, "\ufeff")
	if bom {
		c.errorf(file, 1, RuleBOM, "the file starts with a byte-order mark")
	}
	if strings.HasPrefix(text, "#!") {
		c.errorf(file, 1, RuleShebang, "the file starts with #!; a pack holds text, not a script")
	}
	clean := checkCharacters(c, file, text, lines.line, true)
	checkEnvelopeTag(c, file, text, lines.line)
	checkHostText(c, file, text, 0)
	return clean && !bom
}

// checkValue applies the character, envelope and host text rules to a string
// decoded from front matter, whose escapes can write what the file does not
// hold. Every finding is at the line of the value's key. It reports whether
// the value broke none of the rules.
func checkValue(c *findings, file string, line int, value string) bool {
	at := func(int) int { return line }
	if !utf8.ValidString(value) {
		c.errorf(file, line, RuleUTF8, "the value is not valid UTF-8")
		return false
	}
	clean := checkCharacters(c, file, value, at, false)
	tagged := checkEnvelopeTag(c, file, value, at)
	imitates := checkHostText(c, file, value, line)
	return clean && !tagged && !imitates
}

// checkCharacters refuses every control character but newline and tab, and
// every character that hides or moves text, and reports whether there was
// none. A file may start with a byte-order mark, which checkText reports by
// its own rule.
func checkCharacters(c *findings, file, text string, lineAt func(int) int, isFile bool) bool {
	clean := true
	for i, r := range text {
		switch {
		case r == '\n' || r == '\t' || (isFile && i == 0 && r == '\ufeff'):
		case r == '\r':
			clean = false
			c.errorf(file, lineAt(i), RuleControlCharacter, "a carriage return; use LF line endings")
		case unicode.IsControl(r):
			clean = false
			c.errorf(file, lineAt(i), RuleControlCharacter,
				"control character U+%04X; only newline and tab are allowed", r)
		case formatCharacter(r):
			clean = false
			c.errorf(file, lineAt(i), RuleFormatCharacter,
				"invisible formatting character U+%04X, which can hide or reorder text", r)
		}
	}
	return clean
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

// formatCharacter reports the characters that hide or move other text: every
// format character (Cf: directional controls, zero-width characters, the
// zero-width no-break space, tag characters and more), every variation
// selector, every other default-ignorable code point (fillers, the combining
// grapheme joiner) and the line and paragraph separators.
func formatCharacter(r rune) bool {
	// No ASCII character is in any of these sets.
	if r < utf8.RuneSelf {
		return false
	}
	return r == '\u2028' || r == '\u2029' ||
		unicode.In(r, unicode.Cf, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point)
}

// checkEnvelopeTag refuses a "<" that starts a tag whose name starts with
// envelopeTagPrefix, in any case, with any white space and "/" before the
// name: the tags the host escapes when it quotes data. It reports whether it
// found one.
func checkEnvelopeTag(c *findings, file, text string, lineAt func(int) int) bool {
	found := false
	for offset := 0; ; {
		at := strings.IndexByte(text[offset:], '<')
		if at < 0 {
			return found
		}
		at += offset
		rest := strings.TrimLeftFunc(text[at+1:], isTagPadding)
		if len(rest) >= len(envelopeTagPrefix) && strings.EqualFold(rest[:len(envelopeTagPrefix)], envelopeTagPrefix) {
			found = true
			c.errorf(file, lineAt(at), RuleEnvelopeTag,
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
// A finding is at line, or at the line it is found on when line is 0. It
// reports whether it found one.
func checkHostText(c *findings, file, text string, line int) bool {
	norm := normalize(text)
	found := false
	report := func(offset int) {
		found = true
		at := line
		if at == 0 {
			at = norm.lines.line(offset)
		}
		c.errorf(file, at, RuleHostText, "text the host writes around plugin text; a pack may not imitate it")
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
	return found
}
