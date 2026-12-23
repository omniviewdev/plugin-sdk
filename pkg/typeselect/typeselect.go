// Package typeselect is the one grammar of a selector of resource types: an exact type, "<prefix>/*" for every type
// that begins with the prefix and a slash, or "*" for every type. The provider of a selector is named beside it and has
// no wildcard. The compare is exact, byte for byte.
//
// The package reads the grammar only. A reader of untrusted text bounds its length and refuses control characters
// itself, with the limit of the place it reads for.
//
// testdata/cases.json holds the cases that another implementation of the grammar is held to as well.
package typeselect

import (
	"cmp"
	"strings"
)

const everything = "*"

// prefix returns what every type of a "<prefix>/*" selector begins with, the slash included.
func prefix(pattern string) (string, bool) {
	begins, ok := strings.CutSuffix(pattern, everything)
	return begins, ok && len(begins) > 1 && begins[len(begins)-1] == '/'
}

// Valid reports whether pattern is a selector. A prefix is not empty and holds no "*", and neither does an exact type.
func Valid(pattern string) bool {
	if pattern == everything {
		return true
	}
	if begins, ok := prefix(pattern); ok {
		pattern = begins
	}
	return pattern != "" && !strings.Contains(pattern, everything)
}

// Matches reports whether the selector holds the type.
func Matches(pattern, typ string) bool {
	if pattern == everything || pattern == typ {
		return true
	}
	begins, ok := prefix(pattern)
	return ok && strings.HasPrefix(typ, begins)
}

// Covers reports whether a matches every type that b matches. Both are selectors.
func Covers(a, b string) bool {
	if a == everything || a == b {
		return true
	}
	if b == everything {
		return false
	}
	if inner, ok := prefix(b); ok {
		outer, wide := prefix(a)
		return wide && strings.HasPrefix(inner, outer)
	}
	return Matches(a, b)
}

// Overlaps reports whether some type is matched by both selectors. Two selectors share a type only when one covers the
// other.
func Overlaps(a, b string) bool { return Covers(a, b) || Covers(b, a) }

// Compare orders selectors with the more exact one first: an exact type, then the longer prefix, counted in bytes, then
// "*". It returns 0 for two that are equally exact, which different selectors can be: it gives a list no fixed order.
func Compare(a, b string) int {
	rankA, lengthA := exactness(a)
	rankB, lengthB := exactness(b)
	return cmp.Or(cmp.Compare(rankA, rankB), cmp.Compare(lengthB, lengthA))
}

// The kinds of selectors, the most exact first.
const (
	rankExact = iota
	rankPrefix
	rankEverything
)

// exactness is the kind of a selector and the length of its prefix.
func exactness(pattern string) (int, int) {
	if pattern == everything {
		return rankEverything, 0
	}
	if begins, ok := prefix(pattern); ok {
		return rankPrefix, len(begins)
	}
	return rankExact, 0
}
