package recipe

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// MaxQueryBytes bounds the query that Compile writes.
const MaxQueryBytes = 1 << 20

// The words of a param's value that say where its text comes from in a subject.
const (
	// SubjectID takes the id of the subject's resource.
	SubjectID = "subject.id"
	// SubjectScope is followed by a dimension, and takes the value of that entry of the resource's scope.
	SubjectScope = "subject.scope."
	// subjectPrefix begins the words that are reserved: any other of them is a mistake and no text of a person's.
	subjectPrefix = "subject."
)

// Error is why a recipe was not compiled. Status is what its answer says of it. The text is this package's, and holds
// nothing of the recipe or of a subject.
type Error struct {
	Status signals.Status
	detail string
}

func (e *Error) Error() string { return "recipe: " + e.detail }

func mapping(detail string) *Error {
	return &Error{Status: signals.StatusInvalidMapping, detail: detail}
}

var errQueryBytes = &Error{Status: signals.StatusFailed, detail: "the query is longer than its cap"}

// Refusal is a subject that the query does not ask about, and why.
type Refusal struct {
	Subject signals.QuerySubject
	// Status is invalid_context for a subject that lacks what the recipe takes of it, and ambiguous for subjects that the
	// recipe cannot tell apart.
	Status signals.Status
}

// Compiled is a recipe filled for the subjects of a query.
type Compiled struct {
	// Query is the query to send, and empty when Subjects is: there is then nothing to send.
	Query string
	// Subjects are the subjects that the query asks about, in the order that they were given.
	Subjects []signals.QuerySubject
	// Refused are the other subjects.
	Refused []Refusal

	signal string
	unit   unit.ID
	// labels are the names of the params, sorted, which are the labels that tell a series' subject. index maps the key of
	// their values to the index in Subjects.
	labels []string
	index  map[string]int
	// values are, for each of Subjects, the values of the labels.
	values [][]string
}

// Labels returns the labels, sorted by key, that a series of Subjects[subject] has: those of the params that have a
// text.
func (c *Compiled) Labels(subject int) []signals.Label {
	out := make([]signals.Label, 0, len(c.labels))
	for j, value := range c.values[subject] {
		if value != "" {
			out = append(out, signals.Label{Key: c.labels[j], Value: value})
		}
	}
	return out
}

// param is what a param of a recipe says of where its text comes from.
type param struct {
	// id and dimension say that the text is the subject's: its id, or the entry of its scope of the dimension. literal is
	// the text of a param that is neither, which is that of an input.
	id        bool
	dimension string
	literal   string
}

func (p param) ofSubject() bool { return p.id || p.dimension != "" }

// value returns the text of the param for the subject, and false when the subject has none that a label of a series
// could hold.
func (p param) value(s *signals.QuerySubject) (string, bool) {
	ref := s.Subject.Reference
	if !p.ofSubject() {
		return p.literal, true
	}
	text := ""
	if p.id {
		text = ref.Address.ID
	} else {
		for _, entry := range ref.Address.Scope {
			if entry.Dimension == p.dimension {
				text = entry.Value
				break
			}
		}
	}
	return text, text != "" && len(text) <= signals.MaxLabelValueBytes && utf8.ValidString(text)
}

// template is an expression cut at its placeholders: literals[i] comes before names[i], and the last literal ends it.
type template struct {
	literals []string
	names    []string
}

// Compile fills the recipe for the subjects of a query, from one to signals.MaxSubjects of them.
//
// The error is an *Error: invalid_mapping for a recipe that cannot be filled, whatever the subjects, and failed for
// subjects beyond the cap or a query longer than MaxQueryBytes. A subject that the recipe cannot be filled for is not
// an error: it is in Refused.
func Compile(r signals.Recipe, subjects []signals.QuerySubject) (*Compiled, error) {
	if r.Validate() != nil {
		return nil, mapping("the recipe is not valid")
	}
	if len(subjects) == 0 || len(subjects) > signals.MaxSubjects {
		return nil, &Error{Status: signals.StatusFailed, detail: "there is no subject, or more than the cap allows"}
	}
	params, names, err := readParams(r.Params)
	if err != nil {
		return nil, err
	}
	t, err := cut(r.Expression, params)
	if err != nil {
		return nil, err
	}
	c := &Compiled{signal: r.ID, unit: r.Unit, labels: names, index: make(map[string]int, len(subjects))}
	values := c.admit(params, subjects)
	if len(c.Subjects) == 0 {
		return c, nil
	}
	if c.Query, err = write(t, c.labels, values); err != nil {
		return nil, err
	}
	return c, nil
}

// readParams reads what each param takes, and returns them by name with the names sorted.
func readParams(declared []signals.RecipeParam) (map[string]param, []string, *Error) {
	params := make(map[string]param, len(declared))
	names := make([]string, 0, len(declared))
	hasID := false
	for _, d := range declared {
		if !labelName(d.Name) {
			return nil, nil, mapping("the name of a param is not that of a label")
		}
		var p param
		switch dimension, scope := strings.CutPrefix(d.Value, SubjectScope); {
		case d.Value == SubjectID:
			p.id = true
		case scope && dimension != "":
			p.dimension = dimension
		case ReservedInput(d.Value):
			return nil, nil, mapping("a param takes something of the subject that there is no such thing as")
		default:
			p.literal = d.Value
		}
		hasID = hasID || p.id
		params[d.Name] = p
		names = append(names, d.Name)
	}
	// With a scope alone, one resource would be given the value of all that share it.
	if !hasID {
		return nil, nil, mapping("no param takes the id of the subject")
	}
	slices.Sort(names)
	return params, names, nil
}

// labelName reports whether s is the name of a label that a recipe may match: not one that the server reserves.
func labelName(s string) bool {
	if s == "" || strings.HasPrefix(s, "__") {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if c != '_' && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (i == 0 || c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// cut cuts the expression at its placeholders. Each is the whole value of a matcher of the label of its name, as
// name=~"{{name}}" among the matchers of a selector, each has a param, and each param has one.
//
// The expression is read as the server reads its tokens, so that a matcher in a comment, which the server drops with
// its constraint, or in a string is none, and a placeholder there is refused.
func cut(expression string, params map[string]param) (template, *Error) {
	var t template
	used := make(map[string]bool, len(params))
	// before are the last three tokens, the newest first, and selectors how many braces are open.
	var before [3]string
	selectors, literal, placed := 0, 0, false
	for at := 0; ; {
		token, start, end, ok := nextToken(expression, at)
		if !ok {
			return t, mapping("the expression has an unclosed string, a return in a comment or a backslash outside a string")
		}
		if placed && token != "}" && token != "," {
			return t, mapping("a placeholder is not the whole value of a matcher")
		}
		placed = false
		if token == "" {
			break
		}
		switch name, holds := placeholder(token); {
		case token == "{":
			selectors++
		case token == "}":
			selectors--
		case holds:
			if _, declared := params[name]; !declared {
				return t, mapping("a placeholder has no param")
			}
			if selectors < 1 || before[0] != "=~" || before[1] != name || (before[2] != "{" && before[2] != ",") {
				return t, mapping("a placeholder is not the value of a regular expression matcher of its label")
			}
			used[name] = true
			// The literals keep the quotes around the value.
			t.literals = append(t.literals, expression[literal:start+1])
			t.names = append(t.names, name)
			literal, placed = end-1, true
		}
		before = [3]string{token, before[0], before[1]}
		at = end
	}
	if strings.Count(expression, "{{") != len(t.names) {
		return t, mapping("a placeholder is not the value of a regular expression matcher of its label")
	}
	if len(used) != len(params) {
		return t, mapping("a param has no placeholder")
	}
	t.literals = append(t.literals, expression[literal:])
	return t, nil
}

// placeholder returns the name of the placeholder that a token is the whole double quoted string of.
func placeholder(token string) (string, bool) {
	name, ok := strings.CutPrefix(token, `"{{`)
	if !ok {
		return "", false
	}
	name, ok = strings.CutSuffix(name, `}}"`)
	return name, ok && labelName(name)
}

// nextToken returns the token of the expression from at, past space and comments, with where it starts and ends, and
// the empty token at the end of the expression. A string is one token with its quotes. It returns false for what it
// cannot read as the server does: a string that is not closed, a comment with a return in it and a backslash outside a
// string. Of what is no string it reads only what a matcher is made of: words, =~ and single bytes.
func nextToken(expression string, at int) (string, int, int, bool) {
	for at < len(expression) {
		switch expression[at] {
		case ' ', '\t', '\r', '\n':
			at++
			continue
		case '#':
			next := commentEnd(expression, at)
			if next < 0 {
				return "", at, at, false
			}
			at = next
			continue
		case '\\':
			// No token of the server's begins with one outside a string.
			return "", at, at, false
		}
		end := at + 1
		switch c := expression[at]; {
		case c == '"' || c == '\'' || c == '`':
			if end = stringEnd(expression, at); end < 0 {
				return "", at, at, false
			}
		case wordByte(c):
			for end < len(expression) && wordByte(expression[end]) {
				end++
			}
		case end < len(expression) && (c == '=' || c == '!') && (expression[end] == '~' || expression[end] == '='):
			end++
		}
		return expression[at:end], at, end, true
	}
	return "", at, at, true
}

// commentEnd returns where the comment that begins at at ends, past its newline, and -1 for one with a return that no
// newline follows: the server ends a comment there, and reads what comes after it.
func commentEnd(expression string, at int) int {
	line, next := expression[at:], len(expression)
	if end := strings.IndexByte(line, '\n'); end >= 0 {
		line, next = strings.TrimSuffix(line[:end], "\r"), at+end+1
	}
	if strings.IndexByte(line, '\r') >= 0 {
		return -1
	}
	return next
}

// stringEnd returns where the string that opens at at ends, past its closing quote, and -1 when it has none. A raw
// string, between backticks, has no escapes.
func stringEnd(expression string, at int) int {
	quote := expression[at]
	for end := at + 1; end < len(expression); end++ {
		switch {
		case expression[end] == quote:
			return end + 1
		case expression[end] == '\\' && quote != '`':
			end++
		}
	}
	return -1
}

func wordByte(c byte) bool {
	return c == '_' || c == ':' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// admit sorts the subjects into those that the query asks about and those that are refused, and returns, for each
// label, the values that the query matches it with.
func (c *Compiled) admit(params map[string]param, subjects []signals.QuerySubject) []map[string]struct{} {
	taken := dimensions(params)
	keys := make([]string, len(subjects))
	rows := make([][]string, len(subjects))
	alike := make(map[string]int, len(subjects))
	var key []byte
	for i := range subjects {
		s := &subjects[i]
		if !addressed(&s.Subject, taken) {
			continue
		}
		row := make([]string, len(c.labels))
		key = key[:0]
		whole := true
		for j, name := range c.labels {
			value, ok := params[name].value(s)
			whole = whole && ok
			row[j] = value
			key = appendKey(key, value)
		}
		if !whole {
			continue
		}
		keys[i], rows[i] = string(key), row
		alike[keys[i]]++
	}
	values := make([]map[string]struct{}, len(c.labels))
	for j := range values {
		values[j] = map[string]struct{}{}
	}
	for i := range subjects {
		switch {
		case rows[i] == nil:
			c.Refused = append(c.Refused, Refusal{Subject: subjects[i], Status: signals.StatusInvalidContext})
		case alike[keys[i]] > 1:
			c.Refused = append(c.Refused, Refusal{Subject: subjects[i], Status: signals.StatusAmbiguous})
		default:
			c.index[keys[i]] = len(c.Subjects)
			c.Subjects = append(c.Subjects, subjects[i])
			c.values = append(c.values, rows[i])
			for j, value := range rows[i] {
				values[j][value] = struct{}{}
			}
		}
	}
	return values
}

// dimensions are the dimensions of a scope that the params take.
func dimensions(params map[string]param) map[string]bool {
	out := make(map[string]bool, len(params))
	for _, p := range params {
		if p.dimension != "" {
			out[p.dimension] = true
		}
	}
	return out
}

// addressed reports whether the query can say what the subject is: a resource, and not a part of one, which has no
// label of its own that a recipe takes, so that its series would be the whole's. A scope that no param takes would be
// left out of the query, and the series of the same name elsewhere would be taken with it.
func addressed(s *resourcev2.Subject, taken map[string]bool) bool {
	if s.Reference == nil || s.Part != nil {
		return false
	}
	return !slices.ContainsFunc(s.Reference.Address.Scope, func(entry resourcev2.ScopeEntry) bool {
		return entry.Value != "" && !taken[entry.Dimension]
	})
}

// appendKey appends a value to the key of the values of a subject, with its length, so that no two lists of values have
// one key.
func appendKey(key []byte, value string) []byte {
	const decimal = 10
	key = strconv.AppendInt(key, int64(len(value)), decimal)
	key = append(key, ':')
	return append(key, value...)
}

// write writes the query: the template with, for each placeholder, the pattern that matches the values of its label and
// nothing else. No byte of a value is anything but text of the pattern.
func write(t template, labels []string, values []map[string]struct{}) (string, *Error) {
	patterns := make(map[string]string, len(labels))
	for j, name := range labels {
		sorted := make([]string, 0, len(values[j]))
		for value := range values[j] {
			sorted = append(sorted, value)
		}
		slices.Sort(sorted)
		var b strings.Builder
		for i, value := range sorted {
			if i > 0 {
				b.WriteByte('|')
			}
			b.WriteString(escape(value))
			if b.Len() > MaxQueryBytes {
				return "", errQueryBytes
			}
		}
		patterns[name] = b.String()
	}
	size := 0
	for i, literal := range t.literals {
		size += len(literal)
		if i < len(t.names) {
			size += len(patterns[t.names[i]])
		}
		if size > MaxQueryBytes {
			return "", errQueryBytes
		}
	}
	var out strings.Builder
	out.Grow(size)
	for i, literal := range t.literals {
		out.WriteString(literal)
		if i < len(t.names) {
			out.WriteString(patterns[t.names[i]])
		}
	}
	return out.String(), nil
}

// escape writes a value as the text of a double quoted string that is a regular expression for the value alone.
func escape(value string) string {
	// ASCII alone: the server's lexer refuses a whole query that holds the replacement character as it is.
	quoted := strconv.QuoteToASCII(regexp.QuoteMeta(value))
	// strconv.Quote leaves the other quotes as they are, and one would end a string of its kind that the owner of the
	// recipe wrote the matcher inside.
	out := strings.ReplaceAll(quoted[1:len(quoted)-1], "'", `\x27`)
	return strings.ReplaceAll(out, "`", `\x60`)
}
