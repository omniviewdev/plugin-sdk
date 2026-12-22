package eval

import (
	"strings"
	"unicode/utf8"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
)

// templatePart is one piece of a parsed message: literal text, the value of one evidence item, or the value of a path
// that reads the subject or the element of Each. Exactly one of the three is set, except for an empty message, which is
// one empty literal.
type templatePart struct {
	literal  string
	evidence string
	path     string
}

// evidencePrefix begins the path of an evidence placeholder.
const evidencePrefix = "evidence."

const ellipsis = "\u2026"

// parseTemplate reads a message that check.Validate has admitted: text with {evidence.name} placeholders, and
// {self.facts.name} and {<each variable>.path} placeholders that read the subject or the element. {{ and }}
// stand for the braces. A message that is one literal is cut to check.MaxMessageBytes.
func parseTemplate(message string) []templatePart {
	var parts []templatePart
	var text strings.Builder
	flush := func() {
		if text.Len() > 0 {
			// The rule on hidden characters is an author's, so a pack that loads can hold them.
			parts = append(parts, templatePart{literal: printable(text.String()), evidence: "", path: ""})
			text.Reset()
		}
	}
	for i := 0; i < len(message); i++ {
		switch c := message[i]; {
		case (c == '{' || c == '}') && i+1 < len(message) && message[i+1] == c:
			text.WriteByte(c)
			i++
		case c == '{':
			// Validate refuses a placeholder that is not closed.
			path, _, _ := strings.Cut(message[i+1:], "}")
			flush()
			if name, ok := strings.CutPrefix(path, evidencePrefix); ok {
				parts = append(parts, templatePart{literal: "", evidence: name, path: ""})
			} else {
				parts = append(parts, templatePart{literal: "", evidence: "", path: path})
			}
			i += len(path) + 1
		default:
			text.WriteByte(c)
		}
	}
	flush()
	switch {
	case len(parts) == 0:
		parts = append(parts, templatePart{literal: "", evidence: "", path: ""})
	case len(parts) == 1 && parts[0].literal != "":
		parts[0].literal = clip(parts[0].literal)
	}
	return parts
}

// clip cuts a message to check.MaxMessageBytes on a character boundary, with an ellipsis in place of the rest.
func clip(message string) string {
	if len(message) <= check.MaxMessageBytes {
		return message
	}
	cut := check.MaxMessageBytes - len(ellipsis)
	for cut > 0 && !utf8.RuneStart(message[cut]) {
		cut--
	}
	return message[:cut] + ellipsis
}
