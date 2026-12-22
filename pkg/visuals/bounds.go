package visuals

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	// maxDecodedElements is the most entries of a list that are kept: one more
	// than the longest list of the language, so validation still refuses a list
	// beyond its bound.
	maxDecodedElements = maxSelectorValues + 1
	// maxDecodedString is how much of a longer string is kept: enough for one
	// rune more than the longest bound, the label's, so the string stays too
	// long wherever it stands.
	maxDecodedString = utf8.UTFMax*maxLabelRunes + 1
	// maxListDepth is how deep the lists of a rule are: rule, when, condition,
	// values. Nothing nested further is decoded into a list.
	maxListDepth = 4
	// maxEchoBytes bounds the text of a document that a message repeats.
	maxEchoBytes = 256
)

// The members of a rule that are lists.
const (
	whenMember   = "when"
	valuesMember = "values"
)

// overBounds reports, without decoding or allocating, that raw may hold a
// string or a list longer than any the language admits.
//
//nolint:gosec // G602: every index of commas is checked against its length, which gosec does not follow.
func overBounds(raw []byte) bool {
	// commas counts, for each open container down to maxListDepth, the commas
	// of a list; it is -1 for an object.
	var commas [maxListDepth]int
	depth := 0
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case '"':
			end := stringEnd(raw, i)
			if end-i-1 > maxDecodedString {
				return true
			}
			i = end
		case '[', '{':
			if depth < maxListDepth {
				commas[depth] = 0
				if raw[i] == '{' {
					commas[depth] = -1
				}
			}
			depth++
		case ']', '}':
			depth = max(depth-1, 0)
		case ',':
			level := depth - 1
			if level < 0 || level >= len(commas) || commas[level] < 0 {
				continue
			}
			if commas[level]++; commas[level] == maxDecodedElements {
				return true
			}
		}
	}
	return false
}

// listLongerThan reports, without decoding, that the list raw has more than
// limit entries.
func listLongerThan(raw []byte, limit int) bool {
	depth, commas := 0, 0
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case '"':
			i = stringEnd(raw, i)
		case '[', '{':
			depth++
		case ']', '}':
			depth--
		case ',':
			if depth == 1 {
				commas++
			}
		}
	}
	return commas >= limit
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

// shortenStrings returns the well-formed JSON text with every string that
// decodes to more than maxDecodedString bytes cut after that many.
func shortenStrings(text []byte) []byte {
	var out []byte
	kept := 0 // where the text not yet copied to out starts
	for i := 0; i < len(text); i++ {
		if text[i] != '"' {
			continue
		}
		end := stringEnd(text, i)
		if cut := cutString(text[:end], i+1); cut < end {
			out = append(out, text[kept:cut]...)
			kept = end
		}
		i = end
	}
	if out == nil {
		return text
	}
	return append(out, text[kept:]...)
}

// encodedSize is the length of what [json.Marshal] writes for the string that
// the well-formed literal decodes to. It works a piece at a time, so it never
// holds the string whole.
func encodedSize(literal []byte) int {
	content := literal[1 : len(literal)-1]
	size := len(`""`)
	for start := 0; start < len(content); {
		end := cutString(content, start)
		var piece string
		_ = json.Unmarshal(slices.Concat([]byte{'"'}, content[start:end], []byte{'"'}), &piece) // content is well formed
		encoded, _ := json.Marshal(piece)                                                       // a string always encodes
		size += len(encoded) - len(`""`)
		start = end
	}
	return size
}

// cutString is where the string content of literal, which starts at start, has
// decoded to maxDecodedString bytes; len(literal) when it never does. It never
// splits an escape, a surrogate pair or a rune.
func cutString(literal []byte, start int) int {
	decoded := 0
	for i := start; i < len(literal); {
		var size, bytes int
		if literal[i] == '\\' {
			size, bytes = escape(literal[i:])
		} else {
			var r rune
			r, size = utf8.DecodeRune(literal[i:])
			bytes = utf8.RuneLen(r) // a byte that is not UTF-8 decodes to U+FFFD
		}
		i += size
		if decoded += bytes; decoded >= maxDecodedString {
			return i
		}
	}
	return len(literal)
}

// unicodeEscape is the length of a \u escape.
const unicodeEscape = len(`\u0000`)

// escape is the length of the escape that starts text, a surrogate pair
// counting as one, and the bytes it decodes to.
func escape(text []byte) (int, int) {
	r, ok := escapedRune(text)
	if !ok {
		return len(`\n`), 1
	}
	if !utf16.IsSurrogate(r) {
		return unicodeEscape, utf8.RuneLen(r)
	}
	if next, paired := escapedRune(text[unicodeEscape:]); paired {
		if pair := utf16.DecodeRune(r, next); pair != utf8.RuneError {
			return unicodeEscape + unicodeEscape, utf8.RuneLen(pair)
		}
	}
	return unicodeEscape, utf8.RuneLen(utf8.RuneError)
}

// escapedRune is the value of the \u escape that starts text.
func escapedRune(text []byte) (rune, bool) {
	if len(text) < unicodeEscape || text[0] != '\\' || text[1] != 'u' {
		return 0, false
	}
	value, err := strconv.ParseUint(string(text[len(`\u`):unicodeEscape]), 16, 16)
	return rune(value), err == nil
}

// boundLists returns the well-formed rule with its lists cut to
// maxDecodedElements entries. The entries it leaves out are decoded all the
// same, that many at a time, and the first fault among them is returned: a
// later member of the same name may replace the list, but the rule is still
// refused for what the list held.
func boundLists(rule []byte) ([]byte, error) {
	var lists listBounds
	bounded := editMembers(rule, whenMember, func(when []byte) []byte {
		return lists.bound(when, `{"when":`, `}`, func(condition []byte) []byte {
			if !overBounds(condition) {
				return condition
			}
			return editMembers(condition, valuesMember, func(values []byte) []byte {
				return lists.bound(values, `{"when":[{"values":`, `}]}`, nil)
			})
		})
	})
	return bounded, lists.fault
}

// listBounds cuts the lists of one rule and keeps the first fault of what it
// leaves out.
type listBounds struct{ fault error }

// bound keeps the first maxDecodedElements entries of list, each passed through
// edit. It checks the others as lists of the rule that before and after make.
// Anything but a list within bounds is returned as it is.
func (b *listBounds) bound(list []byte, before, after string, edit func([]byte) []byte) []byte {
	if len(list) == 0 || list[0] != '[' || !overBounds(list) {
		return list
	}
	var kept []byte
	batch := []byte{'['}
	first, count := 0, 0 // of the entries in batch
	for start := 1; ; {
		end := entryEnd(list, start)
		entry := list[start:end]
		if edit != nil {
			entry = edit(entry)
		}
		if count > 0 {
			batch = append(batch, ',')
		}
		batch = append(batch, entry...)
		count++
		last := list[end] == ']'
		if last || count == maxDecodedElements {
			batch = append(batch, ']')
			if first == 0 {
				kept = slices.Clone(batch)
			} else {
				b.check(slices.Concat([]byte(before), batch, []byte(after)), first)
			}
			first, count, batch = first+count, 0, batch[:1]
		}
		if last {
			return kept
		}
		start = end + 1
	}
}

// entryEnd is the index of the comma or the bracket that ends the entry of a
// well-formed list that starts at start.
func entryEnd(list []byte, start int) int {
	depth := 0
	for i := start; ; i++ {
		switch list[i] {
		case '"':
			i = stringEnd(list, i)
		case '[', '{':
			depth++
		case ']', '}':
			if depth == 0 {
				return i
			}
			depth--
		case ',':
			if depth == 0 {
				return i
			}
		}
	}
}

// check decodes rule, whose list starts with the entry at first.
func (b *listBounds) check(rule []byte, first int) {
	if b.fault != nil {
		return
	}
	var decoded Rule
	err := strictDecode(rule, &decoded)
	// The decoder names an entry by its position, "when.3.field": word it with the entry's own.
	var kind *json.UnmarshalTypeError
	if errors.As(err, &kind) {
		if parts := strings.Split(kind.Field, "."); len(parts) > 1 {
			if index, notIndex := strconv.Atoi(parts[1]); notIndex == nil {
				parts[1] = strconv.Itoa(first + index)
				kind.Field = strings.Join(parts, ".")
			}
		}
	}
	b.fault = err
}

// editMembers returns object with the value of every member called name, as
// encoding/json matches names, passed through edit. Any other value is returned
// as it is.
func editMembers(object []byte, name string, edit func([]byte) []byte) []byte {
	decoder, ok := open(object, '{')
	if !ok {
		return object
	}
	out := []byte{'{'}
	for decoder.More() {
		token, _ := decoder.Token() // object is well formed
		key, _ := token.(string)
		var value json.RawMessage
		_ = decoder.Decode(&value)
		if strings.EqualFold(key, name) {
			value = edit(value)
		}
		if len(out) > 1 {
			out = append(out, ',')
		}
		quoted, _ := json.Marshal(key) // a string always encodes
		out = append(append(append(out, quoted...), ':'), value...)
	}
	return append(out, '}')
}

// open starts reading value, and reports whether it is the container that
// delim opens.
func open(value []byte, delim json.Delim) (*json.Decoder, bool) {
	decoder := json.NewDecoder(bytes.NewReader(value))
	token, err := decoder.Token()
	return decoder, err == nil && token == delim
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
