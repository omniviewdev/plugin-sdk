package view

import "strings"

// yamlFault says what is wrong where the parser could not read a file, and what to write. The parser's own sentence is
// only looked up, never said: the one is fixed text of this package, so it holds nothing of the file. It is false for a
// fault that has no sentence here.
func yamlFault(err error) (string, string, bool) {
	const indent = "Indent with spaces, and put a text that starts with @ or ` in quotes."
	const quoted = "Add the closing quote."
	for _, known := range []struct{ parser, fault, hint string }{
		{"mapping values are not allowed in this context", `a ":" stands where no value can start`,
			`Put a text that holds ": " in quotes, or check the indentation.`},
		{"found character that cannot start any token",
			"a tab indents a line, or a value starts with a character such as @ or `", indent},
		{"found a tab character", "a tab stands in the indentation", "Indent with spaces."},
		{"found unexpected end of stream", "a quoted text is not closed", quoted},
		{"found unexpected document indicator", "a quoted text is not closed before a --- line", quoted},
		{"did not find expected ',' or ']'", "a [ ] list is not closed, or an item has no comma after it",
			"Add the , or the ]."},
		{"did not find expected ',' or '}'", "a { } mapping is not closed, or a member has no comma after it",
			"Add the , or the }."},
		{"could not find expected ':'", `a key has no ":" after it`,
			"Write key: value, and indent a line that goes on with the value above it."},
		{"did not find expected '-' indicator", "a line of a list does not start with -",
			"Start each item with -, at the indentation of the others."},
		{"did not find expected key", "a line is indented as no line above it",
			"Give each member the indentation of the members beside it."},
		{"did not find expected node content", "a value is missing, or a [ or { is not closed",
			"Write the value, or close the [ or {."},
		{"block sequence entries are not allowed in this context", "a - starts a list where no list can start",
			"Put the list on the lines below its key, or write it in [ ]."},
		{"mapping keys are not allowed in this context", "a key starts where no key can",
			"Put the key on a line of its own."},
		{"found unknown escape character", `a \ in a text in double quotes starts no escape`,
			`Write \\ for a \, or use single quotes.`},
		{"control characters are not allowed", "the file holds a control character", "Remove the character."},
	} {
		if strings.Contains(err.Error(), known.parser) {
			return known.fault, known.hint, true
		}
	}
	return "", "", false
}
