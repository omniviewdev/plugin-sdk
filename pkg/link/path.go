package link

import (
	"strings"
	"unicode/utf8"
)

// ValidPath says whether a key may be read from a body at a path. Paths are read with the syntax of
// github.com/tidwall/gjson, the one the host reads the field paths of its relationship descriptors with, and a key may
// use the part of it that names a place: members joined by dots, the number of an element of an array, and "#" alone
// for every element of an array (it may not end the path, for that is a count). A dot, and any of the characters
// that gjson reads as syntax, is part of a name when a backslash is before it.
//
// What a key may not use is what makes a read depend on more than the place: the wildcards "*" and "?", queries,
// pipes, modifiers and multipaths. A path that is empty, longer than MaxPathBytes, not valid text, with a control
// character, with an empty member or that ends with a backslash is refused too. The error wraps [ErrInvalid].
func ValidPath(path string) error {
	if path == "" || len(path) > MaxPathBytes || !utf8.ValidString(path) {
		return invalidf("the path %q must be text of 1 to %d bytes", path, MaxPathBytes)
	}
	start := 0
	for i := 0; i < len(path); i++ {
		c := path[i]
		switch {
		case c == '\\':
			i++
			if i == len(path) {
				return invalidf("the path %q ends with a backslash", path)
			}
		case c == '.':
			if err := validSegment(path, path[start:i], false); err != nil {
				return err
			}
			start = i + 1
		case c == '#' && i == start && (i+1 == len(path) || path[i+1] == '.'):
		case strings.IndexByte(`*?|@#(){}[]"!`, c) >= 0:
			return invalidf(
				"the path %q uses %q, which a key may not: escape it with a backslash when it is part of a name",
				path,
				c,
			)
		}
		// An escape quotes syntax, not a control character.
		if path[i] < ' ' || path[i] == 0x7f {
			return invalidf("the path %q holds a control character", path)
		}
	}
	return validSegment(path, path[start:], true)
}

// readsEachElement reports whether a path that [ValidPath] admits has a member that is "#", which reads every element
// of an array. A "#" that a backslash is before is part of a name.
func readsEachElement(path string) bool {
	start := 0
	for i := 0; i <= len(path); i++ {
		switch {
		case i < len(path) && path[i] == '\\':
			i++
		case i == len(path) || path[i] == '.':
			if path[start:i] == "#" {
				return true
			}
			start = i + 1
		}
	}
	return false
}

// validSegment refuses an empty member, and a "#" that ends the path.
func validSegment(path, segment string, last bool) error {
	switch {
	case segment == "":
		return invalidf("the path %q has an empty member", path)
	case segment == "#" && last:
		return invalidf("the path %q ends with #, which counts the elements and reads no value", path)
	}
	return nil
}
