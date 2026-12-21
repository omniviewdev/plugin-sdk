package agent

import (
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/pkg/ident"
)

// typeKey is the key of a use's resource type.
const typeKey = "type"

// UseKind says what a use names.
type UseKind string

// The use kinds. A use names exactly one.
const (
	// UseOp names an operation of a resource type, such as list.
	UseOp UseKind = "op"
	// UseAction names an action of a resource type.
	UseAction UseKind = "action"
	// UseMetric names a metric.
	UseMetric UseKind = "metric"
	// UseQuery names a query.
	UseQuery UseKind = "query"
	// UseHost names an action or tool of the host, as
	// omniview/<area>.<verb>.v<major> (ident.ParseHostActionID).
	UseHost UseKind = "host"
)

// Use is one entry of a skill's uses: a stable reference, exactly one of Op,
// Action, Metric, Query and Host, and the resource type it is about. Every
// kind but Host needs Type; Host takes none. Load checks each against its
// grammar only: whether a host offers what a use names is checked where the
// skill is served.
//
//   - Op is a grouped operation, a word: [a-z][A-Za-z0-9_]*.
//   - Action is an action id and Query a native query language: words of
//     [a-z][a-z0-9_-]* separated by single dots.
//   - Metric is a metric id, words of [a-z][a-z0-9_]* separated by single
//     dots, the grammar of a signal id.
//   - Host is a host action id, omniview/<area>.<verb>.v<major>
//     (ident.ParseHostActionID).
//   - Type is a resource type key, <provider>:<path>: the provider a word of
//     [a-z][a-z0-9_-]*, the path segments of letters, digits, ".", "_" and "-"
//     separated by "/", the first of them empty or not, no other empty, no
//     "." or ".." segment.
//
// Each is at most MaxUseBytes. None can be a URL, a file path or a template.
type Use struct {
	Op     string `json:"op,omitempty"     yaml:"op,omitempty"`
	Action string `json:"action,omitempty" yaml:"action,omitempty"`
	Metric string `json:"metric,omitempty" yaml:"metric,omitempty"`
	Query  string `json:"query,omitempty"  yaml:"query,omitempty"`
	Host   string `json:"host,omitempty"   yaml:"host,omitempty"`
	// Type is the resource type of an op, an action, a metric or a query.
	Type string `json:"type,omitempty" yaml:"type,omitempty"`
}

// Kind returns the kind of a use and the name it gives, or "" for a use that
// does not name exactly one. Load accepts no such use.
func (u Use) Kind() (UseKind, string) {
	var kind UseKind
	var name string
	n := 0
	for _, part := range [...]struct {
		kind UseKind
		name string
	}{{UseOp, u.Op}, {UseAction, u.Action}, {UseMetric, u.Metric}, {UseQuery, u.Query}, {UseHost, u.Host}} {
		if part.name != "" {
			kind, name = part.kind, part.name
			n++
		}
	}
	if n != 1 {
		return "", ""
	}
	return kind, name
}

// uses checks the number of entries before it reads one. A key is a content
// name, cited in the body as [[key]].
func (r *skillReader) uses(value *yaml.Node, line int) map[string]Use {
	if value.Kind != yaml.MappingNode {
		r.usesOK = false
		r.c.errorf(r.file, line, RuleUses, "uses must be a mapping")
		return nil
	}
	if len(value.Content)/pairSize > MaxUses {
		r.usesOK = false
		r.c.errorf(r.file, line, RuleUses, "a skill has at most %d uses", MaxUses)
		return nil
	}
	uses := make(map[string]Use, len(value.Content)/pairSize)
	for i := 0; i+1 < len(value.Content); i += pairSize {
		key, entry := value.Content[i], value.Content[i+1]
		keyLine := fileLine(key.Line)
		if !ident.ValidContentName(key.Value) {
			r.c.errorf(r.file, keyLine, RuleUses, "a use key must match %s", ident.ContentNamePattern)
			continue
		}
		r.useLines[key.Value] = keyLine
		uses[key.Value] = r.use(entry, keyLine)
	}
	return uses
}

// use checks the shape of one use: exactly one kind, a type where the kind
// needs one, and bounded printable values. A host use must parse as a host
// id. Nothing is looked up.
func (r *skillReader) use(entry *yaml.Node, line int) Use {
	if entry.Kind != yaml.MappingNode {
		r.c.errorf(r.file, line, RuleUses, "a use must be a mapping")
		return Use{}
	}
	var u Use
	var kind UseKind
	kinds, hasType, hostLine := 0, false, 0
	for i := 0; i+1 < len(entry.Content); i += pairSize {
		key, value := entry.Content[i], entry.Content[i+1]
		valueLine := fileLine(key.Line)
		text := r.useValue(key.Value, value, valueLine)
		switch key.Value {
		case string(UseOp):
			u.Op = text
		case string(UseAction):
			u.Action = text
		case string(UseMetric):
			u.Metric = text
		case string(UseQuery):
			u.Query = text
		case string(UseHost):
			u.Host, hostLine = text, valueLine
		case typeKey:
			u.Type, hasType = text, true
			continue
		}
		kind = UseKind(key.Value)
		kinds++
	}
	switch {
	case kinds != 1:
		r.c.errorf(r.file, line, RuleUses, "a use names exactly one of %s, %s, %s, %s or %s",
			UseOp, UseAction, UseMetric, UseQuery, UseHost)
	case kind != UseHost && !hasType:
		r.c.errorf(r.file, line, RuleUses, "an %s, %s, %s or %s use needs a %s", UseOp, UseAction, UseMetric,
			UseQuery, typeKey)
	case kind == UseHost && hasType:
		r.c.errorf(r.file, line, RuleUses, "a %s use takes no %s", UseHost, typeKey)
	case kind == UseHost && u.Host != "":
		if _, err := ident.ParseHostActionID(u.Host); err != nil {
			r.c.errorf(r.file, hostLine, RuleUses, "a %s use must be omniview/<area>.<verb>.v<major>", UseHost)
		}
	}
	return u
}

// useGrammar reports whether value follows the grammar of the key it is the
// value of; a host id is checked by its parse.
func useGrammar(key, value string) bool {
	switch UseKind(key) {
	case UseOp:
		return words(value, false, true, false)
	case UseAction, UseQuery:
		return words(value, true, false, true)
	case UseMetric:
		return words(value, false, false, true)
	case UseHost:
		return true
	}
	return resourceTypeKey(value)
}

// words reports whether s is words that start with [a-z] and go on with
// [a-z0-9_], and also "-" when hyphen is set and upper case letters when upper
// is set, separated by single dots when dots is set.
func words(s string, hyphen, upper, dots bool) bool {
	start := true
	for i := range len(s) {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z':
			start = false
		case start:
			return false
		case (c >= '0' && c <= '9') || c == '_', hyphen && c == '-', upper && c >= 'A' && c <= 'Z':
		case dots && c == '.':
			start = true
		default:
			return false
		}
	}
	return !start
}

// resourceTypeKey reports whether s is <provider>:<path> as Use describes it.
func resourceTypeKey(s string) bool {
	provider, rest, ok := strings.Cut(s, ":")
	if !ok || !words(provider, true, false, false) || rest == "" {
		return false
	}
	for i, segment := range strings.Split(rest, "/") {
		switch {
		case segment == "" && i == 0:
		case segment == "", segment == ".", segment == "..":
			return false
		default:
			for j := range len(segment) {
				if c := segment[j]; c != '.' && c != '_' && c != '-' && (c < 'a' || c > 'z') &&
					(c < 'A' || c > 'Z') && (c < '0' || c > '9') {
					return false
				}
			}
		}
	}
	return true
}

// useValue returns a value of a use: a string of at most MaxUseBytes in the
// grammar of its key. The decoded value is also checked by the rules of every
// file.
func (r *skillReader) useValue(key string, value *yaml.Node, line int) string {
	text, ok := stringValue(value)
	if ok {
		checkValue(r.c, r.file, line, text)
	}
	if !ok || text == "" || len(text) > MaxUseBytes || !useGrammar(key, text) {
		r.c.errorf(r.file, line, RuleUses, "a use value must be a string of at most %d bytes in the grammar of "+
			"its key", MaxUseBytes)
		return ""
	}
	return text
}
