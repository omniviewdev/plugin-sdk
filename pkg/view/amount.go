package view

import (
	"math"
	"strconv"

	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// maxAmountBytes is the most bytes of a text that is read as an amount.
const maxAmountBytes = 64

// ParseAmount reads an amount as Kubernetes writes one, such as 1500m, 384Gi, 12 or 1.5e3, into the base unit of the
// unit it is in: cores, bytes or a count. It reports false for text that is no amount or one that no number holds. An
// amount is then not known: it is never zero.
//
// In seconds an amount has no suffix: 1m reads as one minute to a person and as a thousandth of a second to the rules
// of an amount, so it is neither. ParseDuration reads it.
//
// testdata/amounts.json holds cases that another implementation is held to as well.
func ParseAmount(text string, in unit.ID) (float64, bool) {
	if len(text) > maxAmountBytes {
		return 0, false
	}
	at := 0
	if at < len(text) && (text[at] == '+' || text[at] == '-') {
		at++
	}
	start := at
	at = pastDigits(text, at)
	digits := at - start
	if at < len(text) && text[at] == '.' {
		end := pastDigits(text, at+1)
		digits += end - at - 1
		at = end
	}
	if digits == 0 {
		return 0, false
	}
	number, suffix := text[:at], text[at:]
	if in == unit.Seconds && suffix != "" && !isExponent(suffix) {
		return 0, false
	}
	scale, known := scaleOf(suffix)
	if !known {
		if !isExponent(suffix) {
			return 0, false
		}
		number, scale = text, scaleByOne
	}
	value, err := strconv.ParseFloat(number, 64)
	if err != nil {
		return 0, false
	}
	// A fraction of the base unit is divided by a whole number, which is exact where a multiplication by it is not.
	if scale < 0 {
		value /= -scale
	} else {
		value *= scale
	}
	return value, !math.IsInf(value, 0) && !math.IsNaN(value)
}

// What the suffixes of an amount stand for. A negative one divides.
const (
	scaleByOne = 1
	nano       = -1e9
	micro      = -1e6
	milli      = -1e3
	kilo       = 1e3
	mega       = 1e6
	giga       = 1e9
	tera       = 1e12
	peta       = 1e15
	exa        = 1e18
	kibi       = 1 << 10
	mebi       = 1 << 20
	gibi       = 1 << 30
	tebi       = 1 << 40
	pebi       = 1 << 50
	exbi       = 1 << 60
)

// scaleOf is what a suffix multiplies by, or, negated, divides by.
func scaleOf(suffix string) (float64, bool) {
	switch suffix {
	case "":
		return scaleByOne, true
	case "n":
		return nano, true
	case "u":
		return micro, true
	case "m":
		return milli, true
	case "k":
		return kilo, true
	case "M":
		return mega, true
	case "G":
		return giga, true
	case "T":
		return tera, true
	case "P":
		return peta, true
	case "E":
		return exa, true
	case "Ki":
		return kibi, true
	case "Mi":
		return mebi, true
	case "Gi":
		return gibi, true
	case "Ti":
		return tebi, true
	case "Pi":
		return pebi, true
	case "Ei":
		return exbi, true
	}
	return 0, false
}

// isExponent reports whether s is e or E, a sign or none and one digit or more.
func isExponent(s string) bool {
	if len(s) < 2 || s[0] != 'e' && s[0] != 'E' {
		return false
	}
	at := 1
	if s[at] == '+' || s[at] == '-' {
		at++
	}
	return at < len(s) && pastDigits(s, at) == len(s)
}

func pastDigits(s string, at int) int {
	for at < len(s) && s[at] >= '0' && s[at] <= '9' {
		at++
	}
	return at
}
