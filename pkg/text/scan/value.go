package scan

import (
	"bytes"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// The classes of a byte, for the loops that read a line byte by byte.
const (
	isSpaceByte  = 1 << iota
	isLetterByte // a letter, an underscore or an @, which a name may begin with
	isDigitByte
	isKeyByte  // what the name of a field is made of
	isStopByte // what ends a word: a space, a quote, a bracket, a comma, an equals sign, and what is not ASCII
	isFarByte  // what ends a URL or a path
)

//nolint:gochecknoglobals // An immutable table, built once, which the loops that read a line look up a byte in.
var byteClass = byteClasses()

func byteClasses() [256]uint8 {
	var t [256]uint8
	for b := range t {
		c := byte(b)
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '_', c == '@':
			t[b] = isLetterByte | isKeyByte
		case c >= '0' && c <= '9':
			t[b] = isDigitByte | isKeyByte
		case c == '.', c == '-', c == '/':
			t[b] = isKeyByte
		case c == ' ', c == '\t', c == '\r', c == '\n':
			t[b] = isSpaceByte | isStopByte | isFarByte
		case c < ' ', c >= unicode.MaxASCII, c == '"', c == '`', c == '<', c == '>':
			t[b] = isStopByte | isFarByte
		case strings.IndexByte("()[]{},;|=", c) >= 0:
			t[b] = isStopByte
		}
	}
	return t
}

func isSpace(c byte) bool  { return byteClass[c]&isSpaceByte != 0 }
func isLetter(c byte) bool { return byteClass[c]&isLetterByte != 0 }
func isDigit(c byte) bool  { return c >= '0' && c <= '9' }

// isWordByte reports whether c is a letter, a digit or an underscore.
func isWordByte(c byte) bool {
	return byteClass[c]&(isLetterByte|isDigitByte) != 0 && c != '@'
}

const (
	// maxNumber is the length of the longest text that is read as a number.
	maxNumber = 32
	// minHexID is the length from which a hexadecimal number is an id.
	minHexID = 16
	null     = "null"
	uuidLen  = len("00000000-0000-0000-0000-000000000000")
)

// kindOf says what a value is, by its text alone.
func (s *Scanner) kindOf(b []byte) Kind {
	if len(b) == 0 {
		return KindText
	}
	c := b[0]
	if c > ' ' && c < '0' && c != '-' && c != '+' && c != '.' && c != '/' {
		return KindText
	}
	switch {
	case isDigit(c) || c == '-' || c == '+' || c == '.':
		if _, kind := Number(b); kind != KindNone {
			return kind
		}
		if _, end, ok := s.timeAt(b, 0); ok && end == len(b) {
			return KindTime
		}
	case c == '/':
		if len(b) > 1 && b[1] != '/' && bytes.IndexByte(b, ' ') < 0 {
			return KindPath
		}
		return KindText
	case c == 't' || c == 'f' || c == 'n':
		if kind := constant(b); kind != KindText {
			return kind
		}
	}
	switch {
	case isHexByte(c) && isID(b):
		return KindID
	case (isHexByte(c) || c == ':') && isAddress(b):
		return KindAddress
	case isURL(b):
		return KindURL
	}
	return KindText
}

// constant is the kind of a word such as true or null, and KindText for any other.
func constant(b []byte) Kind {
	switch string(b) {
	case "true", "false":
		return KindBool
	case null, "nil":
		return KindNull
	}
	return KindText
}

func isHexByte(c byte) bool {
	return isDigit(c) || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

// isID reports whether b is a UUID, or a long hexadecimal number that holds a digit.
func isID(b []byte) bool {
	if len(b) < minHexID {
		return false
	}
	digit, dashes := false, 0
	for _, c := range b {
		switch {
		case isDigit(c):
			digit = true
		case c == '-':
			dashes++
		case !isHexByte(c):
			return false
		}
	}
	return digit && (dashes == 0 || len(b) == uuidLen && dashes == 4)
}

// isAddress reports whether b is an IP address, with or without a port or the length of a prefix.
func isAddress(b []byte) bool {
	dots, colons := 0, 0
	group, longest := 0, 0 // digits between two separators
	hex := false
	for i, c := range b {
		switch {
		case isHexByte(c):
			hex = hex || !isDigit(c)
			group++
			longest = max(longest, group)
			continue
		case c == '.':
			dots++
		case c == ':':
			colons++
		case c == '/' && i > 0 && dots+colons > 1:
			return number(b[i+1:]) >= 0 && len(b)-i <= len("/128") && len(b)-i > 1
		default:
			return false
		}
		if c == '.' && group == 0 {
			return false
		}
		group = 0
	}
	const v4Dots, v6Colons, v4Digits, v6Digits = 3, 7, 3, 4
	if dots == 0 {
		short := colons < v6Colons && bytes.Contains(b, []byte("::"))
		return longest > 0 && longest <= v6Digits && (colons == v6Colons || short)
	}
	if colons == 1 {
		port := bytes.IndexByte(b, ':')
		return !hex && dots == v4Dots && port+1 < len(b) && number(b[port+1:]) >= 0
	}
	return !hex && dots == v4Dots && colons == 0 && longest <= v4Digits && group > 0
}

// isURL reports whether b begins with a scheme and "://".
func isURL(b []byte) bool {
	i := bytes.IndexByte(b, ':')
	return i > 1 && i+len("://") < len(b) && b[i+1] == '/' && b[i+2] == '/' && isLetter(b[0]) &&
		bytes.IndexByte(b, ' ') < 0
}

// Number reads a number, with a unit or without, and says what it is: KindNumber, KindDuration in seconds, KindSize in
// bytes, or KindNone for any other text. Two values compare only when they are of one kind.
func Number(b []byte) (float64, Kind) {
	if len(b) == 0 || len(b) > maxNumber {
		return 0, KindNone
	}
	if b[0] == '+' {
		b = b[1:]
	}
	n := numberEnd(b)
	if n == 0 {
		return 0, KindNone
	}
	f := float(b[:n])
	if n == len(b) {
		return f, KindNumber
	}
	if size := sizeUnit(b[n:]); size != 0 {
		return f * size, KindSize
	}
	// A duration may have several parts, as 1m30.5s.
	sum, sign := 0.0, 1.0
	if b[0] == '-' {
		sign = -1
	}
	for {
		b = b[n:]
		unit, length := durationUnit(b)
		if length == 0 {
			return 0, KindNone
		}
		sum += f * unit.Seconds()
		if b = b[length:]; len(b) == 0 {
			return sum, KindDuration
		}
		if n = numberEnd(b); n == 0 || b[0] == '-' {
			return 0, KindNone
		}
		f = sign * float(b[:n])
	}
}

// numberEnd returns the length of the decimal number that b begins with.
func numberEnd(b []byte) int {
	start := 0
	if len(b) > 0 && b[0] == '-' {
		start = 1
	}
	end := digitsEnd(b, start)
	if end < len(b) && b[end] == '.' {
		if fraction := digitsEnd(b, end+1); fraction > end+1 {
			end = fraction
		}
	}
	if end == start {
		return 0
	}
	if end < len(b) && (b[end] == 'e' || b[end] == 'E') {
		exponent := end + 1
		if exponent < len(b) && (b[exponent] == '-' || b[exponent] == '+') {
			exponent++
		}
		if last := digitsEnd(b, exponent); last > exponent {
			end = last
		}
	}
	return end
}

// digitsEnd returns the index after the digits that begin at b[i].
func digitsEnd(b []byte, i int) int {
	for i < len(b) && isDigit(b[i]) {
		i++
	}
	return i
}

// float returns the value of a text that numberEnd has measured.
func float(b []byte) float64 {
	const short = 15 // digits that a float64 holds exactly
	if len(b) <= short {
		if n := number(b); n >= 0 {
			return float64(n)
		}
	}
	f, _ := strconv.ParseFloat(string(b), 64) // Out of range is infinity, which compares as it should.
	return f
}

func sizeUnit(b []byte) float64 {
	const k, ki = 1e3, 1 << 10
	switch string(b) {
	case "B":
		return 1
	case "kB", "KB":
		return k
	case "MB":
		return k * k
	case "GB":
		return k * k * k
	case "TB":
		return k * k * k * k
	case "KiB", "Ki":
		return ki
	case "MiB", "Mi":
		return ki * ki
	case "GiB", "Gi":
		return ki * ki * ki
	case "TiB", "Ti":
		return ki * ki * ki * ki
	default:
		return 0
	}
}

// durationUnit reads the unit that b begins with. It returns the unit and its length, 0 when there is none.
func durationUnit(b []byte) (time.Duration, int) {
	n := 0
	for n < len(b) && !isDigit(b[n]) {
		n++
	}
	switch string(b[:n]) {
	case "ns":
		return time.Nanosecond, n
	case "us", "µs", "μs":
		return time.Microsecond, n
	case "ms":
		return time.Millisecond, n
	case "s":
		return time.Second, n
	case "m":
		return time.Minute, n
	case "h":
		return time.Hour, n
	case "d":
		return hoursOfDay * time.Hour, n
	default:
		return 0, 0
	}
}
