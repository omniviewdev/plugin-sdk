package resourcev2

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxPluralBytes is the longest plural of a resource type.
const MaxPluralBytes = 128

// validatePlural admits the plural of a resource type: it is drawn in the host's own sentences. An author is held to it
// (see [ValidateAuthoredCatalog]). A host that reads one that breaks it keeps the type and reads no plural.
func validatePlural(plural string) error {
	if len(plural) > MaxPluralBytes {
		return invalid("plural must be at most 128 bytes")
	}
	hidden := func(r rune) bool { return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) }
	if !utf8.ValidString(plural) || strings.ContainsFunc(plural, hidden) || strings.TrimSpace(plural) != plural {
		return invalid("plural must be one line of text with no space at either end")
	}
	return nil
}

// sentPlural is the plural as it can be sent: the wire carries UTF-8 only. A host drops any other that breaks a rule.
func sentPlural(plural string) string {
	if !utf8.ValidString(plural) {
		return ""
	}
	return plural
}
