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

// listShape is a member of an object that holds a list: how many of its entries
// are kept, and the lists of each entry.
type listShape struct {
	name    string
	keep    int
	entries []listShape
}

// ruleLists are the lists of a rule. One entry more is kept than the language
// admits, so validation still refuses a list beyond its bound.
func ruleLists() []listShape {
	return []listShape{{name: whenMember, keep: maxDecodedElements, entries: []listShape{
		{name: valuesMember, keep: maxDecodedElements},
	}}}
}

// cutter cuts the lists of one document and keeps the first fault of what it
// leaves out.
type cutter struct {
	decode func([]byte) error // decodes a document of the kind, strictly
	fault  error
}

// boundLists returns the well-formed object with its lists cut to what shapes
// keeps of them; object itself when none is longer. The entries it leaves out
// are decoded all the same, a few at a time, and the first fault among them is
// returned: a later member of the same name may replace the list, but the
// document is still refused for what the list held.
func boundLists(object []byte, shapes []listShape, decode func([]byte) error) ([]byte, error) {
	c := cutter{decode: decode, fault: nil}
	bounded := c.object(object, shapes, "", "", nil)
	return bounded, c.fault
}

// object cuts the lists of object. before and after make, around it, the
// smallest document that holds it, and at are the positions it has there in the
// lists above it.
func (c *cutter) object(object []byte, shapes []listShape, before, after string, at []int) []byte {
	return editMembers(object, func(key, value []byte) []byte {
		name := memberName(key)
		for i := range shapes {
			if shape := &shapes[i]; strings.EqualFold(name, shape.name) { // as encoding/json matches names
				// The key is written as the document wrote it: a fault names the member that way.
				return c.list(value, shape, before+"{"+string(key)+":", "}"+after, at)
			}
		}
		return value
	})
}

// list keeps the first entries of list, cutting the lists of each, and checks
// the others. Anything but a list with something to cut is returned as it is.
func (c *cutter) list(list []byte, shape *listShape, before, after string, at []int) []byte {
	if len(list) == 0 || list[0] != '[' || (shape.entries == nil && !listLongerThan(list, shape.keep)) {
		return list
	}
	var kept []byte
	batch := []byte{'['}
	first, count, changed := 0, 0, false // count and first are of the entries in batch
	for start := 1; ; {
		end := entryEnd(list, start)
		entry := bytes.TrimSpace(list[start:end])
		if shape.entries != nil && overBounds(entry) {
			cut := c.object(entry, shape.entries, before+"[", "]"+after, append(at, first+count))
			changed = changed || len(cut) != len(entry)
			entry = cut
		}
		if count > 0 {
			batch = append(batch, ',')
		}
		batch = append(batch, entry...)
		count++
		last := list[end] == ']'
		if last || count == shape.keep {
			batch = append(batch, ']')
			if first == 0 {
				kept = slices.Clone(batch)
			} else {
				changed = true
				c.check(slices.Concat([]byte(before), batch, []byte(after)), at, first)
			}
			first, count, batch = first+count, 0, batch[:1]
		}
		if last {
			break
		}
		start = end + 1
	}
	if !changed {
		return list
	}
	return kept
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

// check decodes document, in which a list starts with the entry at first, below
// entries at the positions at of the lists above it.
func (c *cutter) check(document []byte, at []int, first int) {
	if c.fault != nil {
		return
	}
	err := c.decode(document)
	// The decoder names an entry by its position, "when.3.field": word each with the entry's own.
	var kind *json.UnmarshalTypeError
	if errors.As(err, &kind) {
		parts := strings.Split(kind.Field, ".")
		for level := 0; level <= len(at) && 2*level+1 < len(parts); level++ {
			index, notIndex := strconv.Atoi(parts[2*level+1])
			if notIndex != nil {
				break
			}
			if level < len(at) {
				index = at[level]
			} else {
				index += first
			}
			parts[2*level+1] = strconv.Itoa(index)
		}
		kind.Field = strings.Join(parts, ".")
	}
	c.fault = err
}

// editMembers returns the well-formed object with the value of each member
// passed through edit, which returns the value or a shorter one. Anything but
// an object, and an object with no value changed, is returned as it is.
func editMembers(object []byte, edit func(key, value []byte) []byte) []byte {
	if len(object) == 0 || object[0] != '{' {
		return object
	}
	var out []byte
	kept := 0 // where the text not yet copied to out starts
	eachMember(object, func(key []byte, start, end int) {
		if next := edit(key, object[start:end]); len(next) != end-start {
			out = append(append(out, object[kept:start]...), next...)
			kept = end
		}
	})
	if out == nil {
		return object
	}
	return append(out, object[kept:]...)
}

// eachMember calls visit with the quoted key of each member of the well-formed
// object, and where its value starts and ends.
func eachMember(object []byte, visit func(key []byte, start, end int)) {
	for i := skipSpace(object, 1); object[i] != '}'; {
		keyEnd := stringEnd(object, i) + 1
		start := skipSpace(object, skipSpace(object, keyEnd)+1) // past the colon
		end := entryEnd(object, start)
		visit(object[i:keyEnd], start, start+len(bytes.TrimRight(object[start:end], jsonSpace)))
		if object[end] == '}' {
			return
		}
		i = skipSpace(object, end+1)
	}
}

// jsonSpace is the white space of JSON.
const jsonSpace = " \t\r\n"

func skipSpace(text []byte, i int) int {
	for strings.IndexByte(jsonSpace, text[i]) >= 0 {
		i++
	}
	return i
}

// memberName is the string that the quoted key decodes to, or nothing for a key
// longer than the name of any member that is looked for.
func memberName(key []byte) string {
	if len(key) > maxDecodedString {
		return ""
	}
	if bytes.IndexByte(key, '\\') < 0 {
		return string(key[1 : len(key)-1])
	}
	var name string
	_ = json.Unmarshal(key, &name) // the key is well formed
	return name
}

// firstValue is the first JSON value of data and where it ends; nil when data
// does not start with one.
func firstValue(data []byte) ([]byte, int) {
	if json.Valid(data) {
		return bytes.Trim(data, jsonSpace), len(data)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	var value json.RawMessage
	if decoder.Decode(&value) != nil {
		return nil, 0
	}
	return value, int(decoder.InputOffset())
}

// decodesAs decodes document strictly as a T, to find its fault.
func decodesAs[T any](document []byte) error {
	var into T
	return strictDecode(document, &into)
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
