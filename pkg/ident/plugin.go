package ident

import "errors"

// MaxPluginIDBytes is the longest plugin id. An id, an underscore and a 64-byte tool id make at most 128 bytes, the
// length that [ValidMCPName] allows.
const MaxPluginIDBytes = 63

// ContentNamePattern states the rule of [ValidContentName] as a regular expression, for messages and documents. Check
// a name with ValidContentName.
const ContentNamePattern = "^[a-z0-9_]{1,48}$"

// MCPNamePattern states the rule of [ValidMCPName] as a regular expression, for messages and documents. Check a name
// with ValidMCPName.
const MCPNamePattern = "^[A-Za-z0-9_.-]{1,128}$"

const (
	// maxContentNameBytes is the upper bound that ContentNamePattern states.
	maxContentNameBytes = 48
	// maxMCPNameBytes is the upper bound that MCPNamePattern states.
	maxMCPNameBytes = 128
)

var (
	errPluginIDForm = errors.New("plugin id must be lower case letters, digits, hyphens and dots, start and end with a " +
		"letter or digit, and have no two dots in a row")
	errPluginIDLength     = errors.New("plugin id must be at most 63 bytes")
	errPluginIDUnderscore = errors.New("plugin id must not contain an underscore")
	errPluginIDReserved   = errors.New("plugin id is reserved for the host")
)

// CheckPluginID checks the id of a plugin. A plugin id is at most [MaxPluginIDBytes] bytes, holds no underscore, is not
// the reserved id [HostPlugin], and is a valid path component (see [ClassifyComponent]) of a stricter form: it starts
// and ends with a lower case letter or a digit, its other bytes are lower case letters, digits, hyphens and dots, and
// no two dots are in a row. [ClassifyComponent] itself is unchanged; only plugin ids have this form.
//
// With no underscore in the id, <plugin>_<local> names one plugin and one local name, so two names that differ are
// two things. The error is one fixed sentence for each rule and never holds the text of the id.
func CheckPluginID(id string) error {
	if ClassifyComponent(id) != ComponentValid {
		return errPluginIDForm
	}
	if len(id) > MaxPluginIDBytes {
		return errPluginIDLength
	}
	for i := range len(id) {
		if id[i] == '_' {
			return errPluginIDUnderscore
		}
	}
	if !pluginIDForm(id) {
		return errPluginIDForm
	}
	if ReservedPluginID(id) {
		return errPluginIDReserved
	}
	return nil
}

// ReservedPluginID reports whether id is the plugin id that the host keeps for itself, [HostPlugin]. It is the one rule
// of [CheckPluginID] that a host words in its own product sentence.
func ReservedPluginID(id string) bool {
	return id == HostPlugin
}

// ValidContentName reports whether s is the local name of a prompt or a skill: 1 to 48 bytes of lower case letters,
// digits and underscores. It is the rule that [ContentNamePattern] states.
func ValidContentName(s string) bool {
	if s == "" || len(s) > maxContentNameBytes {
		return false
	}
	for i := range len(s) {
		if !wordByte(s[i]) {
			return false
		}
	}
	return true
}

// ValidMCPName reports whether s is a name that an MCP client may see: 1 to 128 bytes of letters, digits,
// underscores, dots and hyphens. It is the rule that [MCPNamePattern] states.
func ValidMCPName(s string) bool {
	if s == "" || len(s) > maxMCPNameBytes {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !wordByte(c) && (c < 'A' || 'Z' < c) && c != '.' && c != '-' {
			return false
		}
	}
	return true
}

// MCPName writes the name that an MCP client sees for something that a plugin offers: <plugin>_<local>. The caller has
// checked the plugin with [CheckPluginID] and the local name with [ValidToolID] or [ValidContentName]; MCPName checks
// nothing. For such a pair the name passes [ValidMCPName], and no two pairs write one name, because the plugin id holds
// no underscore. The host's own tools are the pair [HostPlugin] and the tool name.
func MCPName(plugin, local string) string {
	return plugin + mcpSeparator + local
}

// pluginIDForm reports whether id starts and ends with a lower case letter or a digit, holds only lower case letters,
// digits, hyphens and dots, and has no two dots in a row.
func pluginIDForm(id string) bool {
	if id == "" || !alnumLower(id[0]) || !alnumLower(id[len(id)-1]) {
		return false
	}
	for i := 1; i < len(id)-1; i++ {
		c := id[i]
		if !alnumLower(c) && c != '-' && (c != '.' || id[i-1] == '.') {
			return false
		}
	}
	return true
}

func alnumLower(c byte) bool {
	return 'a' <= c && c <= 'z' || '0' <= c && c <= '9'
}
