package visuals

import "unicode/utf8"

const (
	// maxDecodedElements is the most entries of a list that are decoded: one
	// more than the longest list of the language, so validation still refuses
	// a list beyond its bound.
	maxDecodedElements = maxSelectorValues + 1
	// maxListDepth is how deep the lists of a rule are: rule, when, condition,
	// values. Nothing nested further is decoded into a list.
	maxListDepth = 4
	// maxEchoBytes bounds the text of a document that a message repeats.
	maxEchoBytes = 256
)

// listScanner walks the structure of a JSON text without decoding it.
type listScanner struct {
	depth int
	// commas counts, for each open container down to maxListDepth, the commas
	// of a list; it is -1 for an object.
	commas [maxListDepth]int
	// cut is the depth of the list whose tail is being left out, or 0.
	cut int
}

func (s *listScanner) open(list bool) {
	if s.depth < maxListDepth {
		s.commas[s.depth] = -1
		if list {
			s.commas[s.depth] = 0
		}
	}
	s.depth++
}

// comma reports whether the comma ends the last entry that is kept of its list.
func (s *listScanner) comma() bool {
	level := s.depth - 1
	if s.cut != 0 || level < 0 || level >= maxListDepth || s.commas[level] < 0 {
		return false
	}
	s.commas[level]++
	if s.commas[level] != maxDecodedElements {
		return false
	}
	s.cut = s.depth
	return true
}

// boundLists leaves out of every list of raw the entries after the first
// maxDecodedElements, so a list is never decoded much past its bound. It
// returns raw itself, and false, when no list is that long. The result means
// something only when raw is well-formed JSON.
func boundLists(raw []byte) ([]byte, bool) {
	var scanner listScanner
	var out []byte
	kept := 0 // where the text not yet copied to out starts
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case '"':
			i = stringEnd(raw, i)
		case '[', '{':
			scanner.open(raw[i] == '[')
		case ']', '}':
			if scanner.cut != 0 && scanner.cut == scanner.depth {
				kept, scanner.cut = i, 0
			}
			scanner.depth--
		case ',':
			if scanner.comma() {
				out = append(out, raw[kept:i]...)
			}
		}
	}
	if out == nil {
		return raw, false
	}
	if scanner.cut == 0 {
		out = append(out, raw[kept:]...)
	}
	return out, true
}

// stringEnd is the index of the quote that closes the string opened at start,
// or len(raw) when none does.
func stringEnd(raw []byte, start int) int {
	for i := start + 1; i < len(raw); i++ {
		switch raw[i] {
		case '\\':
			i++
		case '"':
			return i
		}
	}
	return len(raw)
}

// echo cuts text of a document to what a message repeats.
func echo(text string) string {
	if len(text) <= maxEchoBytes {
		return text
	}
	end := maxEchoBytes
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + "…"
}
