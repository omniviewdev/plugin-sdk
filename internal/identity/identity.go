// Package identity holds identity rules shared by SDK state and wire admission.
package identity

import "strings"

// MaxConnectionIDBytes is the native metadata byte limit for a plugin-defined
// connection ID. Credential attachments must address the same connection unchanged.
const MaxConnectionIDBytes = 4096

// ComponentClass distinguishes state validation failures without carrying the input.
type ComponentClass uint8

// Only ComponentValid admits the name. The other classes preserve the local
// state's distinct malformed-name, trailing-dot, and reserved-device errors.
const (
	ComponentValid ComponentClass = iota
	ComponentInvalid
	ComponentTrailingDot
	ComponentReserved
)

// ClassifyComponent checks installed plugin IDs and capability filenames. State
// has no grammar-level byte limit; a wire protocol can bound length separately.
func ClassifyComponent(name string) ComponentClass {
	if name == "" || name == "." || name == ".." {
		return ComponentInvalid
	}
	baseEnd := len(name)
	for i := range len(name) {
		c := name[i]
		if c == '.' && i < baseEnd {
			baseEnd = i
		}
		if !isComponentByte(c) {
			return ComponentInvalid
		}
	}
	if name[len(name)-1] == '.' {
		return ComponentTrailingDot
	}
	if reservedDeviceBase(name[:baseEnd]) {
		return ComponentReserved
	}
	return ComponentValid
}

func isComponentByte(c byte) bool {
	switch c {
	case '-', '_', '.':
		return true
	default:
		return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
	}
}

// Windows reserves these device names even when they have an extension. The
// numbered forms end in one digit from 1 to 9; COM0 and LPT10 are ordinary bases.
func reservedDeviceBase(base string) bool {
	switch len(base) {
	case len("CON"):
		return strings.EqualFold(base, "CON") || strings.EqualFold(base, "PRN") ||
			strings.EqualFold(base, "AUX") || strings.EqualFold(base, "NUL")
	case len("COM1"):
		prefix, digit := base[:len(base)-1], base[len(base)-1]
		return '1' <= digit && digit <= '9' && (strings.EqualFold(prefix, "COM") || strings.EqualFold(prefix, "LPT"))
	default:
		return false
	}
}
