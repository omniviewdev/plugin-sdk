package check

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/omniviewdev/plugin-sdk/pkg/ident"
)

// textMode says which characters a text may hold, beyond valid UTF-8.
type textMode int

const (
	// textLine is one line of text: no control character, no format character (a bidirectional mark is one).
	textLine textMode = iota
	// textParagraph is text of several lines: a line feed is also allowed.
	textParagraph
	// textToken is one word: no space either.
	textToken
)

// textProblem returns the sentence for the first rule that text breaks, or an empty string. Text that a person or an
// agent reads holds no control character and no format character, which can make it read in another order than it is
// stored or hide a part of it. The sentences hold no text of the pack.
func textProblem(noun, text string, minBytes, maxBytes int, mode textMode) string {
	if len(text) < minBytes || len(text) > maxBytes {
		if minBytes > 0 {
			return fmt.Sprintf("%s is %d to %d bytes", noun, minBytes, maxBytes)
		}
		return fmt.Sprintf("%s is at most %d bytes", noun, maxBytes)
	}
	if !utf8.ValidString(text) {
		return noun + " is valid UTF-8"
	}
	if strings.ContainsFunc(text, func(r rune) bool { return !allowedRune(r, mode) }) {
		if mode == textToken {
			return noun + " has no space, control or format character"
		}
		return noun + " has no control or format character"
	}
	return ""
}

// allowedRune reports whether text of the mode may hold r. Of the separators it refuses the line and paragraph
// separators of Unicode, which a reader shows as a break.
func allowedRune(r rune, mode textMode) bool {
	switch {
	case r == '\n':
		return mode == textParagraph
	case unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp):
		return false
	case mode == textToken:
		return !unicode.IsSpace(r)
	default:
		return true
	}
}

// isIdentifier reports whether s is a plain name: letters, digits and underscores, not starting with a digit.
func isIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		c := s[i]
		letter := c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		if !letter && (i == 0 || c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// isName reports whether s is [a-z0-9][a-z0-9.-]*: the form of the name of a check, of a fix, of a framework, of a
// detector and of a skill.
func isName(s string) bool {
	if s == "" || !isLowerOrDigit(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if c := s[i]; !isLowerOrDigit(c) && c != '.' && c != '-' {
			return false
		}
	}
	return true
}

func isLowerOrDigit(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') }

// isClass reports whether s is a class: words of lower case letters, digits and hyphens, with a dot between two words.
func isClass(s string) bool {
	if s == "" {
		return false
	}
	for word := range strings.SplitSeq(s, ".") {
		if word == "" || !isClassWord(word) {
			return false
		}
	}
	return true
}

// isClassWord reports whether s is lower case letters, digits and hyphens.
func isClassWord(s string) bool {
	for i := range len(s) {
		if c := s[i]; !isLowerOrDigit(c) && c != '-' {
			return false
		}
	}
	return true
}

// classGlob is the end of a class that stands for every class that begins with what comes before it.
const classGlob = ".*"

// isClassPattern reports whether s is a class, or a prefix of one that ends in .*.
func isClassPattern(s string) bool {
	if prefix, glob := strings.CutSuffix(s, classGlob); glob {
		return isClass(prefix)
	}
	return isClass(s)
}

// classPatternMatches reports whether the class matches the pattern, a class or a prefix that ends in .*.
func classPatternMatches(pattern, class string) bool {
	if prefix, glob := strings.CutSuffix(pattern, classGlob); glob {
		return strings.HasPrefix(class, prefix+".")
	}
	return pattern == class
}

// isSignal reports whether s is the name of a signal: words of a lower case letter followed by lower case letters,
// digits, underscores and hyphens, with a dot between two words.
func isSignal(s string) bool {
	if s == "" {
		return false
	}
	for word := range strings.SplitSeq(s, ".") {
		if word == "" || word[0] < 'a' || word[0] > 'z' {
			return false
		}
		for i := 1; i < len(word); i++ {
			if c := word[i]; !isLowerOrDigit(c) && c != '_' && c != '-' {
				return false
			}
		}
	}
	return true
}

// isPluginID reports whether s is the id of a plugin.
func isPluginID(s string) bool { return ident.CheckPluginID(s) == nil }

// wellFormedID reports whether id is the id of a check in the form the format allows: <owner>/<name>, the owner a
// plugin id, at most MaxIDBytes. It is the one form of id that an issue may show.
func wellFormedID(id string) bool {
	owner, name, ok := strings.Cut(id, "/")
	return ok && len(id) <= MaxIDBytes && isPluginID(owner) && isName(name)
}

// celWord reports whether s is a word that CEL keeps, which an expression cannot use as a name.
func celWord(s string) bool {
	switch s {
	case "true", "false", "null", "in", "as", "break", "const", "continue", "else", "for", "function", "if", "import",
		"let", "loop", "package", "namespace", "return", "var", "void", "while":
		return true
	default:
		return false
	}
}

// templateProblem returns the first problem of a message, in the grammar of Check.Message, or an empty string. The text
// holds placeholders: {evidence.name}, {self.facts.name} and {<each variable>.path}. {{ and }} stand for the braces.
// evidence holds the names of the evidence values of the check and as is the variable of each, or empty.
func templateProblem(message string, evidence map[string]struct{}, as string) string {
	for i := 0; i < len(message); i++ {
		switch c := message[i]; {
		case c == '{' && i+1 < len(message) && message[i+1] == '{':
			i++
		case c == '}' && i+1 < len(message) && message[i+1] == '}':
			i++
		case c == '}':
			return "a } has no { before it: write }} for a brace"
		case c == '{':
			end := strings.IndexByte(message[i:], '}')
			if end < 0 {
				return "a placeholder is not closed: write {{ for a brace"
			}
			if problem := placeholderProblem(message[i+1:i+end], evidence, as); problem != "" {
				return problem
			}
			i += end
		}
	}
	return ""
}

// evidenceName is the word of the evidence values of a check: the field that holds them and the root of their
// placeholders.
const evidenceName = "evidence"

// evidencePathLen is the count of names in the path of an evidence placeholder: evidence and the name of the value.
const evidencePathLen = 2

// placeholderProblem returns the problem of the path between the braces of one placeholder.
func placeholderProblem(path string, evidence map[string]struct{}, as string) string {
	names := strings.Split(path, ".")
	for _, name := range names {
		if !isIdentifier(name) {
			return "a placeholder is not a path of names separated by dots"
		}
	}
	switch root := names[0]; {
	case root == evidenceName:
		if len(names) != evidencePathLen {
			return "an evidence placeholder names one value, as {evidence.name}"
		}
		if _, ok := evidence[names[1]]; !ok {
			return "an evidence placeholder names an evidence value that the check does not have"
		}
		return ""
	case root == selfName || (as != "" && root == as):
		return ""
	default:
		return "a placeholder reads evidence, self or the variable of each"
	}
}
