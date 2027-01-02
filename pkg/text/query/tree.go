package query

import (
	"strings"
	"unicode"
)

// Node is a part of a search: And, Or, Not, Text, Regex, Field or Pattern. Its String is a search that Parse reads back
// as the same tree.
//
//sumtype:decl
type Node interface {
	String() string
	node()
}

// And matches a line that every one of its parts matches.
type And []Node

// Or matches a line that one of its parts matches.
type Or []Node

// Not matches a line that its part does not match.
type Not struct{ Node Node }

// Text matches a line that holds it.
type Text string

// Regex matches a line that holds a match of the regular expression, in the syntax of Go.
type Regex string

// Field matches a line by the value of the field with this name. The field "level" is the level of the line when the
// value names one.
type Field struct {
	Name  string
	Op    Op
	Value string
	// Glob says that each * in Value stands for any text. Such a value holds no space, quote or bracket.
	Glob bool
}

// Pattern matches a line whose message is this text, in which each <_> stands for any text.
type Pattern string

// Op is how a field is compared with the value of a search.
type Op uint8

// The ways to compare. Equal compares the text, and the others compare numbers, durations, sizes or levels.
const (
	Equal Op = iota
	Greater
	GreaterOrEqual
	Less
	LessOrEqual
)

// String returns the operator as it stands after the colon. Equal is written by none.
func (o Op) String() string {
	switch o {
	case Greater:
		return ">"
	case GreaterOrEqual:
		return ">="
	case Less:
		return "<"
	case LessOrEqual:
		return "<="
	case Equal:
	}
	return ""
}

func (And) node()     {}
func (Or) node()      {}
func (Not) node()     {}
func (Text) node()    {}
func (Regex) node()   {}
func (Field) node()   {}
func (Pattern) node() {}

// String returns the parts with a space between them.
func (n And) String() string { return join(n, " ") }

// String returns the parts with OR between them. Values of one field share its name, as in status:(500 OR 503).
func (n Or) String() string {
	name, ok := n.sameField()
	parts := make([]string, len(n))
	for i, part := range n {
		if ok {
			_, parts[i] = fieldOf(part)
		} else if and, isAnd := part.(And); isAnd {
			parts[i] = and.String() // OR binds less than a space
		} else {
			parts[i] = inBrackets(part)
		}
	}
	all := strings.Join(parts, " OR ")
	if ok {
		return keyText(name) + ":(" + all + ")"
	}
	return all
}

// sameField returns the name of the field that every part is about.
func (n Or) sameField() (string, bool) {
	name := ""
	for i, part := range n {
		field, value := fieldOf(part)
		if value == "" || i > 0 && field != name {
			return "", false
		}
		name = field
	}
	return name, len(n) > 1
}

// fieldOf returns the two sides of the colon of a Field or a Pattern. They are empty for another node.
func fieldOf(n Node) (string, string) {
	switch n := n.(type) {
	case Field:
		return n.Name, n.value()
	case Pattern:
		return fieldPattern, quote(string(n))
	case And, Or, Not, Text, Regex:
	}
	return "", ""
}

// String returns the part with a dash before it.
func (n Not) String() string {
	if inner, ok := n.Node.(Not); ok {
		return "-(" + inner.String() + ")"
	}
	return "-" + inBrackets(n.Node)
}

// String returns the word, in quotes when it would mean something else without them.
func (n Text) String() string {
	s := string(n)
	switch {
	case s == wordAnd, s == wordOr, s == wordNot, !isWord(s), s[0] == '-', s[0] == '/', strings.Contains(s, ":"):
		return quote(s)
	}
	return s
}

// String returns the expression between slashes.
func (n Regex) String() string {
	var out strings.Builder
	out.WriteByte('/')
	for i := 0; i < len(n); i++ {
		switch {
		case n[i] == '\\' && i+1 < len(n):
			out.WriteByte(n[i])
			i++
		case n[i] == '/':
			out.WriteByte('\\')
		}
		out.WriteByte(n[i])
	}
	out.WriteByte('/')
	return out.String()
}

// String returns name:value, with the operator between them.
func (n Field) String() string {
	name, value := keyText(n.Name), n.value()
	if strings.HasPrefix(value, "//") || strings.HasPrefix(value, ":") { // as in https:// and std::io, which are text
		name = quote(n.Name)
	}
	return name + ":" + value
}

func (n Field) value() string {
	s := n.Value
	if !isWord(s) || strings.Contains(s, "*") != n.Glob || s[0] == '>' || s[0] == '<' {
		s = quote(s)
	}
	return n.Op.String() + s
}

// String returns the pattern as the value of pattern.
func (n Pattern) String() string { return fieldPattern + ":" + quote(string(n)) }

func join(nodes []Node, between string) string {
	parts := make([]string, len(nodes))
	for i, n := range nodes {
		parts[i] = inBrackets(n)
	}
	return strings.Join(parts, between)
}

// inBrackets returns a part as it stands inside another one.
func inBrackets(n Node) string {
	switch n := n.(type) {
	case And:
		return "(" + n.String() + ")"
	case Or:
		if _, ok := n.sameField(); !ok {
			return "(" + n.String() + ")"
		}
	case Not, Text, Regex, Field, Pattern:
	}
	return n.String()
}

func keyText(name string) string {
	if n := keyEnd(name); n == 0 || n < len(name) {
		return quote(name)
	}
	return name
}

// isWord reports whether s is read as one word without quotes.
func isWord(s string) bool {
	return s != "" && !strings.ContainsAny(s, `()"`) && strings.IndexFunc(s, unicode.IsSpace) < 0
}

func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}
