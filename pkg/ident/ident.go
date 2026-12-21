// Package ident holds the rules for every id and name that the SDK and a host check: the ids of plugins, actions and
// tools, the names that an MCP client sees, and the path components that name an installed plugin.
//
// A plugin names its own tools. A tool id is 1 to 64 bytes of lower case letters, digits and underscores:
// [ValidToolID] is the rule, and [ToolIDPattern] states it as a pattern.
//
// The host provides actions and tools of its own, all under one reserved plugin id, [HostPlugin]. A host id has one
// form:
//
//	omniview/<area>.<verb>.v<major>
//
// An example is omniview/graph.action_runs.v1. The area groups what the host offers, the verb says what it does, and
// the major is the version of the contract of the id. [ParseHostActionID] reads the form into a [HostActionID], and
// [HostActionID.String] writes it.
//
// # Host ids
//
// A host id holds these parts, and nothing else:
//
//   - The plugin id omniview and a slash.
//   - The area and the verb, joined by a dot. Each is one lower case letter followed by lower case letters, digits and
//     underscores: [a-z][a-z0-9_]*.
//   - A dot, the letter v and the major. The major is a positive integer without a leading zero, at most 2147483647.
//
// There is one parse and one writer. An id that parses writes back the text it was parsed from, so an id has one
// text. A [HostActionID] that was built by hand is not checked: String and MCPName write what its fields say, and
// ParseHostActionID(id.String()) says whether it is an id.
//
// # MCP names
//
// An MCP client sees a host tool under its MCP name, not its id. [HostActionID.MCPName] writes it as
// omniview_<area>_<verb>. It leaves out the major, because a host lists one major of an id at a time. It must pass
// [ValidToolID], so the parse refuses an id whose name would be longer than 64 bytes: the area and the verb hold at
// most 54 bytes between them.
//
// A name does not say which id it came from. Two majors of one area and verb write the same name, and so do two ids
// that differ only in where an underscore falls between the area and the verb. A host that lists several ids has to
// check their names for duplicates.
//
// # Plugin ids and MCP names
//
// A plugin id is checked by [CheckPluginID]: at most [MaxPluginIDBytes] bytes, no underscore, not
// [HostPlugin], and a lower case form: it starts and ends with a letter or a digit, holds only letters, digits, hyphens
// and dots, and has no two dots in a row. The local name of a prompt or a skill is checked by [ValidContentName].
// [MCPName] joins a plugin id and a local name as <plugin>_<local>. Because an id holds no underscore, the name tells
// one plugin and one local name, and [ValidMCPName] accepts it: an id of at most 63 bytes, an underscore and a tool
// id of at most 64 bytes make at most 128 bytes.
//
// # Path components
//
// [ClassifyComponent] checks the name of an installed plugin or a capability file as a path component, and
// [MaxConnectionIDBytes] bounds a connection id.
//
// # Growth
//
// The package imports no other package of the SDK, so every package may use it.
package ident

import (
	"errors"
	"math"
	"strconv"
	"strings"
)

// HostPlugin is the plugin id that the host reserves for the actions and tools it provides itself.
const HostPlugin = "omniview"

// ToolIDPattern states the rule of [ValidToolID] as a regular expression, for messages and documents. Check an id with
// ValidToolID.
const ToolIDPattern = "^[a-z0-9_]{1,64}$"

const (
	// maxToolIDBytes is the upper bound that ToolIDPattern states.
	maxToolIDBytes = 64

	hostPrefix   = HostPlugin + "/"
	mcpSeparator = "_"
	mcpPrefix    = HostPlugin + mcpSeparator
	majorPrefix  = "v"

	// maxMajor is the largest major that every int holds, and maxMajorDigits is its length in decimal digits.
	maxMajor       = math.MaxInt32
	maxMajorDigits = len("2147483647")
	decimalBase    = 10
)

var (
	errNotHost = errors.New("host action id must have the form " + hostPrefix + "<area>.<verb>.v<major>")
	errWord    = errors.New("host action id area and verb must match [a-z][a-z0-9_]*")
	errMajor   = errors.New("host action id major must be a positive integer without a leading zero, at most " +
		strconv.Itoa(maxMajor))
	errTooLong = errors.New("host action id area and verb leave an MCP name of more than " +
		strconv.Itoa(maxToolIDBytes) + " bytes")
)

// HostActionID is the id of an action or tool that the host provides: omniview/<area>.<verb>.v<major>.
//
// Make one with [ParseHostActionID]. A value built by hand is not checked.
type HostActionID struct {
	// Area groups what the host offers, such as graph.
	Area string
	// Verb says what it does, such as find.
	Verb string
	// Major is the version of the contract of the id. A parsed id has a major of at least 1.
	Major int
}

// ParseHostActionID reads an id of the form omniview/<area>.<verb>.v<major>. The package doc states the rules. An id
// that breaks one is refused with an error that says which part is wrong. The error never holds the text of the id.
func ParseHostActionID(s string) (HostActionID, error) {
	rest, ok := strings.CutPrefix(s, hostPrefix)
	if !ok {
		return HostActionID{}, errNotHost
	}
	area, rest, ok := strings.Cut(rest, ".")
	if !ok || !validWord(area) {
		return HostActionID{}, errWord
	}
	verb, rest, ok := strings.Cut(rest, ".")
	if !ok || !validWord(verb) {
		return HostActionID{}, errWord
	}
	major, ok := parseMajor(rest)
	if !ok {
		return HostActionID{}, errMajor
	}
	if mcpNameLen(area, verb) > maxToolIDBytes {
		return HostActionID{}, errTooLong
	}
	return HostActionID{Area: area, Verb: verb, Major: major}, nil
}

// String writes the id in the form that [ParseHostActionID] reads.
func (id HostActionID) String() string {
	return hostPrefix + id.Area + "." + id.Verb + "." + majorPrefix + strconv.Itoa(id.Major)
}

// MCPName writes the name that an MCP client sees for the tool: omniview_<area>_<verb>. It leaves out the major. The
// name of a parsed id passes [ValidToolID].
func (id HostActionID) MCPName() string {
	return mcpPrefix + id.Area + mcpSeparator + id.Verb
}

// ValidToolID reports whether id is a tool id: 1 to 64 bytes of lower case letters, digits and underscores. It is the
// rule that [ToolIDPattern] states.
func ValidToolID(id string) bool {
	if id == "" || len(id) > maxToolIDBytes {
		return false
	}
	for i := range len(id) {
		if !wordByte(id[i]) {
			return false
		}
	}
	return true
}

// mcpNameLen is the length of the MCP name of an area and a verb.
func mcpNameLen(area, verb string) int {
	return len(mcpPrefix) + len(area) + len(mcpSeparator) + len(verb)
}

// wordByte reports whether c may follow the first byte of an area or a verb. It is every byte of a tool id.
func wordByte(c byte) bool {
	return 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '_'
}

// validWord reports whether s matches [a-z][a-z0-9_]*.
func validWord(s string) bool {
	if s == "" || s[0] < 'a' || 'z' < s[0] {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !wordByte(s[i]) {
			return false
		}
	}
	return true
}

// parseMajor reads the letter v and a positive integer without a leading zero, at most maxMajor. It looks at no more
// than maxMajorDigits digits, so a long text costs a fixed amount.
func parseMajor(s string) (int, bool) {
	digits, ok := strings.CutPrefix(s, majorPrefix)
	if !ok || digits == "" || digits[0] == '0' || len(digits) > maxMajorDigits {
		return 0, false
	}
	var n int64
	for i := range len(digits) {
		c := digits[i]
		if c < '0' || '9' < c {
			return 0, false
		}
		n = n*decimalBase + int64(c-'0')
	}
	if n > maxMajor {
		return 0, false
	}
	return int(n), true
}
