package signals

import "math/bits"

// A long text is read eight bytes at a time up to its first byte that needs a look. In each word, the lowest high bit
// that is left is the first such byte; a borrow can only set bits above it.
const (
	wordBytes = 8
	wordLows  = 0x0101010101010101
	wordHighs = 0x8080808080808080
)

// loadWord returns the first eight bytes of s, which has them.
func loadWord[S ~string | ~[]byte](s S) uint64 {
	_ = s[wordBytes-1]
	return uint64(s[0]) | uint64(s[1])<<8 | uint64(s[2])<<16 | uint64(s[3])<<24 |
		uint64(s[4])<<32 | uint64(s[5])<<40 | uint64(s[6])<<48 | uint64(s[7])<<56
}

// notPrintable marks the bytes of a word that are a control character below the space, or no ASCII.
func notPrintable(w uint64) uint64 { return (w-wordLows*' ') & ^w | w }

// holding marks the bytes of a word that are b.
func holding(w uint64, b byte) uint64 {
	w ^= wordLows * uint64(b)
	return (w - wordLows) & ^w
}

// plainBody returns how many bytes at the start of a body are printable ASCII, rounded down to a word when it ends in
// the last one.
func plainBody(body []byte) int {
	const del = 0x7f
	i := 0
	for ; i+wordBytes <= len(body); i += wordBytes {
		w := loadWord(body[i:])
		if found := (notPrintable(w) | holding(w, del)) & wordHighs; found != 0 {
			return i + bits.TrailingZeros64(found)/wordBytes
		}
	}
	return i
}

// plainJSON returns how many bytes at the start of a text a JSON string holds as they are, rounded down like plainBody.
func plainJSON[S ~string | ~[]byte](text S) int {
	i := 0
	for ; i+wordBytes <= len(text); i += wordBytes {
		w := loadWord(text[i:])
		if found := (notPrintable(w) | holding(w, '"') | holding(w, '\\')) & wordHighs; found != 0 {
			return i + bits.TrailingZeros64(found)/wordBytes
		}
	}
	return i
}
