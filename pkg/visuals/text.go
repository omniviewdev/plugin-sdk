package visuals

import (
	"crypto/sha256"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The character rules of the language.
const (
	maxIconBytes   = 64
	maxFieldBytes  = 64
	maxPluginBytes = 128
	maxPackIDBytes = 128
)

// ValidPackID reports whether id is "<pluginId>/<name>" with id characters.
func ValidPackID(id string) bool {
	plugin, rest, ok := strings.Cut(id, "/")
	return ok && len(id) <= maxPackIDBytes && pluginID(plugin) && rest != "" && idText(rest)
}

// plainText is UTF-8 without control characters.
func plainText(text string) bool {
	if !utf8.ValidString(text) {
		return false
	}
	for _, r := range text {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func idText(text string) bool {
	for i := range len(text) {
		c := text[i]
		if !asciiAlnum(c) && c != '.' && c != '_' && c != ':' && c != '/' && c != '-' {
			return false
		}
	}
	return true
}

func asciiAlnum(c byte) bool { return asciiLetter(c) || asciiDigit(c) }

func asciiLetter(c byte) bool { return asciiLower(c) || (c >= 'A' && c <= 'Z') }

func asciiLower(c byte) bool { return c >= 'a' && c <= 'z' }

func asciiDigit(c byte) bool { return c >= '0' && c <= '9' }

// factName is the SDK fact-name syntax [a-z][a-zA-Z0-9.]{0,63}.
func factName(name string) bool {
	if name == "" || len(name) > maxFieldBytes || !asciiLower(name[0]) {
		return false
	}
	for i := 1; i < len(name); i++ {
		if c := name[i]; !asciiAlnum(c) && c != '.' {
			return false
		}
	}
	return true
}

// fieldName admits fact names and host-derived scope dimension names.
func fieldName(name string) bool {
	if name == "" || len(name) > maxFieldBytes || !asciiLetter(name[0]) {
		return false
	}
	for i := 1; i < len(name); i++ {
		if c := name[i]; !asciiAlnum(c) && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func pluginID(id string) bool {
	if id == "" || len(id) > maxPluginBytes {
		return false
	}
	for i := range len(id) {
		if c := id[i]; !asciiAlnum(c) && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func iconName(name string) bool {
	if name == "" || len(name) > maxIconBytes {
		return false
	}
	for i := range len(name) {
		if c := name[i]; !asciiLower(c) && !asciiDigit(c) && c != '-' {
			return false
		}
	}
	return true
}

// uploadedImageID is the id of an image a person uploaded to a host: the
// lowercase SHA-256 of its bytes, in hexadecimal.
func uploadedImageID(id string) bool {
	if len(id) != sha256.Size*2 {
		return false
	}
	for i := range len(id) {
		if c := id[i]; !asciiDigit(c) && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
