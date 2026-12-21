package signals

import (
	"math"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// FromJSON returns the frame that a document of the window JSON holds (see the description at the top of json.go).
// It exists for the round trip of the encoder and for Go consumers of the window's frames, and a window reads the
// document in TypeScript. The document is not trusted: the decoder is strict, and it bounds what it allocates by
// the caps of limits.go, in the same way as FromProto does.
//
// It refuses what the grammar does not have: a document that is not UTF-8 or not JSON, a member that a frame does
// not have or that comes twice, a number that JSON does not write, a string with an escape that JSON does not have
// or with a surrogate that has no partner, and text after the frame. It refuses a column that does not have as many
// values as the frame has rows, and it checks that before it makes the column, so a document that says 10,000 rows
// and holds no values costs nothing. It refuses a code that its column cannot hold and an int or a time beyond
// MaxSafeInt, and it refuses a word that is not in the vocabulary of the kind, the status, the identity scope, the
// causes and the field types. It makes each column once, and a string column's blob is sized from the text of its
// array.
//
// A document that fails a check is refused with an *Error: by RuleWire when it is not the window JSON of a frame,
// and by the rule of the contract that it breaks when it is. FromJSON does not run Validate, which the host does, so
// that a frame that breaks a rule of the contract is refused in one place, and an enum code that no word has is kept
// as it came.
func FromJSON(data []byte) (Frame, error) {
	d := jsonDecoder{data: data}
	f := d.document()
	if d.err != nil {
		return Frame{}, d.err
	}
	return f, nil
}

// jsonDecoder reads a document. It keeps the first refusal and stops at it.
type jsonDecoder struct {
	data    []byte
	pos     int
	err     *Error
	scratch []byte
	// limited says that the string that is being read is held to limit bytes, which is what is left of the text budget
	// of a subject. The reader refuses it where it passes the limit, and has not copied what is over it.
	limited bool
	limit   int
	// textLeft is what is left of the text budget of the subject that is being read.
	textLeft int
}

// fail refuses the document as one that is not the window JSON of a frame, and says where it was read.
func (d *jsonDecoder) fail(detail string) {
	if d.err == nil {
		d.err = refuseWire("", NoRow, detail+" (at byte "+strconv.Itoa(d.pos)+")")
	}
}

// failRule refuses the document by a rule of the contract.
func (d *jsonDecoder) failRule(rule Rule, field string, row int, detail string) {
	if d.err == nil {
		d.err = refuse(rule, field, row, detail)
	}
}

func (d *jsonDecoder) document() Frame {
	var f Frame
	if !utf8.Valid(d.data) {
		d.fail("the document is not UTF-8")
		return f
	}
	var (
		s                                                     schema
		haveKind, haveVersion, haveRows, haveFields, haveMeta bool
	)
	d.object([]string{jsonKind, jsonVersion, jsonRows, jsonFields, jsonMeta}, func(key string) {
		switch key {
		case jsonKind:
			f.Meta.Kind, s = d.kind()
			haveKind = true
		case jsonVersion:
			f.Meta.Version = d.version()
			haveVersion = true
		case jsonRows:
			f.Rows = d.rowCount(&s, haveKind)
			haveRows = true
		case jsonFields:
			if !haveKind || !haveRows {
				d.fail("the kind and the rows come before the fields")
				return
			}
			f.Fields = d.fields(f.Rows, &s)
			haveFields = true
		case jsonMeta:
			d.meta(&f.Meta)
			haveMeta = true
		}
	})
	if d.err == nil && (!haveKind || !haveVersion || !haveRows || !haveFields || !haveMeta) {
		d.fail("a member of the frame is missing")
	}
	if d.skipSpace(); d.err == nil && d.pos != len(d.data) {
		d.fail("there is text after the frame")
	}
	if d.err == nil && frameSize(&f) > MaxResponseBytes {
		d.failRule(RuleSize, "", NoRow, "the frame holds more bytes than the cap allows")
	}
	return f
}

// kind reads the kind, which must be one of the four, with the schema that it has.
func (d *jsonDecoder) kind() (Kind, schema) {
	kind := Kind(d.str())
	s, ok := schemaOf(kind)
	if d.err == nil && !ok {
		d.failRule(RuleKind, "", NoRow, "the kind of the frame is not a kind of frame")
	}
	return kind, s
}

// version reads the pair of numbers of the type version.
func (d *jsonDecoder) version() Version {
	var numbers [2]int64
	n := 0
	d.array(func(i int) {
		if i >= len(numbers) {
			d.fail("the version has more than two numbers")
			return
		}
		numbers[i] = d.integer()
		if numbers[i] < 0 {
			d.failRule(RuleVersion, "", NoRow, "the type version has a number below zero")
		}
		n++
	})
	if d.err == nil && n != len(numbers) {
		d.fail("the version is not a major number and a minor number")
	}
	return Version{Major: int(numbers[0]), Minor: int(numbers[1])}
}

// rowCount reads the number of rows, which is at most the cap of the kind.
func (d *jsonDecoder) rowCount(s *schema, haveKind bool) int {
	limit := MaxRows
	if haveKind {
		limit = s.maxRows
	}
	rows := d.integer()
	if d.err == nil && (rows < 0 || rows > int64(limit)) {
		d.failRule(RuleRows, "", NoRow, "the frame has more rows than its kind allows")
	}
	return int(max(0, min(rows, int64(limit))))
}

func (d *jsonDecoder) fields(rows int, s *schema) []Field {
	var out []Field
	d.array(func(i int) {
		if i >= maxFields {
			d.failRule(RuleFields, "", NoRow, "the frame has more fields than any kind has")
			return
		}
		if out == nil {
			out = make([]Field, 0, maxFields)
		}
		out = append(out, Field{})
		d.field(&out[i], rows, s.roleAt(i))
	})
	return out
}

func (d *jsonDecoder) field(f *Field, rows int, role string) {
	haveName, haveColumn := false, false
	keys := []string{jsonName, jsonDisplay, jsonType, jsonUnit, jsonLabels, jsonGrid, jsonDeltas, jsonValues}
	d.object(keys, func(key string) {
		switch key {
		case jsonName:
			f.Name, haveName = d.str(), true
		case jsonDisplay:
			f.Display = d.str()
		case jsonType:
			f.Type = d.fieldType(role)
		case jsonUnit:
			f.Unit = unit.ID(d.str())
		case jsonLabels:
			f.Labels = d.labels(RuleLabels, role)
		default:
			haveColumn = true
			d.column(f, key, rows, role)
		}
	})
	if d.err == nil && (!haveName || !haveColumn || f.Type == "") {
		d.fail("a field has no name, no type or no column")
	}
}

func (d *jsonDecoder) fieldType(role string) FieldType {
	t := FieldType(d.str())
	if d.err == nil && t.Code() == 0 {
		d.failRule(RuleFieldType, role, NoRow, "the type of the field is not a field type")
	}
	return t
}

// column reads the column of a field, which is the grid or the steps of a time field, or the values of any other type.
func (d *jsonDecoder) column(f *Field, key string, rows int, role string) {
	switch {
	case f.Type == "":
		d.fail("the type of a field comes before its column")
	case f.Type == TypeTime && key == jsonGrid:
		f.Grid = d.grid(role)
	case f.Type == TypeTime && key == jsonDeltas:
		f.Times, f.Valid = d.times(rows, role)
	case f.Type != TypeTime && key == jsonValues:
		d.values(f, rows, role)
	default:
		d.fail("a field has a column that its type does not have")
	}
}

// grid reads the pair of numbers of a time field on a grid.
func (d *jsonDecoder) grid(role string) Grid {
	var numbers [2]int64
	n := 0
	d.array(func(i int) {
		if i >= len(numbers) {
			d.failRule(RuleGrid, role, NoRow, "a grid has more than a start and a step")
			return
		}
		numbers[i] = d.safeInteger(RuleGrid, role, NoRow)
		n++
	})
	if d.err == nil && n != len(numbers) {
		d.failRule(RuleGrid, role, NoRow, "a grid has no start and step")
	}
	if d.err == nil && numbers[1] <= 0 {
		d.failRule(RuleGrid, role, NoRow, "the step of a grid is not above zero")
	}
	return Grid{From: numbers[0], Step: numbers[1]}
}

// values reads the column of a field that is not a time field.
func (d *jsonDecoder) values(f *Field, rows int, role string) {
	switch f.Type {
	case TypeNumber:
		f.Numbers, f.Valid = decodeColumn(d, rows, role, func(row int) float64 { return d.float(role, row) })
	case TypeInt:
		f.Ints, f.Valid = decodeColumn(d, rows, role, func(row int) int64 { return d.safeInteger(RuleSafeInt, role, row) })
	case TypeString:
		f.Blob, f.Offsets, f.Valid = d.stringColumn(rows, role)
	case TypeBool:
		f.Bits, f.Valid = d.boolColumn(rows, role)
	case TypeEnum:
		f.Codes, f.Valid = decodeColumn(d, rows, role, func(row int) uint16 {
			return uint16(d.unsigned(RuleEnum, role, row, math.MaxUint16)) //nolint:gosec // The number is at most MaxUint16.
		})
	case TypeSubject, TypeSource:
		f.Refs, f.Valid = decodeColumn(d, rows, role, func(row int) uint32 { return d.unsigned32(RuleColumn, role, row) })
	case TypeTime:
		d.fail("a time field has its times as a grid or as steps")
	}
	f.Numbers, f.Ints, f.Blob = nilIfEmpty(f.Numbers), nilIfEmpty(f.Ints), nilIfEmpty(f.Blob)
	f.Bits, f.Codes, f.Refs = nilIfEmpty(f.Bits), nilIfEmpty(f.Codes), nilIfEmpty(f.Refs)
}

// times reads the steps of a time field that is not on a grid, and makes the times of them: the running sum of the
// steps of the rows that have a value.
func (d *jsonDecoder) times(rows int, role string) ([]int64, []byte) {
	var at int64
	times, valid := decodeColumn(d, rows, role, func(row int) int64 {
		step := d.safeInteger(RuleSafeInt, role, row)
		at += step
		if !safeInt(at) {
			d.failRule(RuleSafeInt, role, row, "a time is beyond the range that a window holds")
		}
		return at
	})
	return nilIfEmpty(times), valid
}

// decodeColumn reads the values of a column: an array of exactly rows elements, each a value or null. It makes the
// column once, and the validity bits at the first null, and it makes nothing for an array that cannot hold the rows.
func decodeColumn[T any](d *jsonDecoder, rows int, role string, read func(row int) T) ([]T, []byte) {
	if !d.fits(rows, role) {
		return nil, nil
	}
	vals := make([]T, rows)
	valid := validity{hint: rows}
	d.elements(rows, role, func(i int) {
		if d.null() {
			valid.push(false)
			return
		}
		vals[i] = read(i)
		valid.push(true)
	})
	return vals, valid.bytes()
}

func (d *jsonDecoder) stringColumn(rows int, role string) ([]byte, []uint32, []byte) {
	if !d.fits(rows, role) {
		return nil, nil, nil
	}
	size := d.arraySize()
	if d.err != nil {
		return nil, nil, nil
	}
	if size > MaxResponseBytes {
		d.failRule(RuleSize, role, NoRow, "a column holds more bytes than the cap allows")
		return nil, nil, nil
	}
	// The text of the array is as long as the blob that it makes, or longer, so that the blob never grows.
	blob, offsets := make([]byte, 0, size), make([]uint32, 1, rows+1)
	valid := validity{hint: rows}
	d.elements(rows, role, func(_ int) {
		if d.null() {
			valid.push(false)
		} else {
			blob = d.stringInto(blob)
			valid.push(true)
		}
		offsets = append(offsets, u32(len(blob)))
	})
	return blob, offsets, valid.bytes()
}

func (d *jsonDecoder) boolColumn(rows int, role string) ([]byte, []byte) {
	if !d.fits(rows, role) {
		return nil, nil
	}
	var bits bitset
	bits.size(rows)
	valid := validity{hint: rows}
	d.elements(rows, role, func(_ int) {
		if d.null() {
			bits.push(false)
			valid.push(false)
			return
		}
		bits.push(d.boolean())
		valid.push(true)
	})
	return bits.bits, valid.bytes()
}

// fits reports whether the rest of the document can hold an array of rows elements, which takes two bytes for each:
// the element, and the comma or the bracket after it. A column that is checked by this is not made for a document
// that cannot hold it.
func (d *jsonDecoder) fits(rows int, role string) bool {
	d.skipSpace()
	if d.pos < len(d.data) && len(d.data)-d.pos-1 < 2*rows {
		d.failRule(RuleColumn, role, NoRow, "the field does not have as many values as the frame has rows")
		return false
	}
	return d.err == nil
}

// elements reads an array of exactly rows elements and calls each for each of them, so that each never gets a row
// beyond the rows.
func (d *jsonDecoder) elements(rows int, role string, each func(i int)) {
	n := 0
	d.array(func(i int) {
		if i >= rows {
			d.failRule(RuleColumn, role, NoRow, "the field has more values than the frame has rows")
			return
		}
		each(i)
		n++
	})
	if d.err == nil && n != rows {
		d.failRule(RuleColumn, role, NoRow, "the field does not have as many values as the frame has rows")
	}
}

// object reads an object whose members are among keys, in any order and each once. It calls read for each member,
// with the key as keys spells it, and read reads the member's value. A member that keys does not have, or one that
// comes twice, is refused.
func (d *jsonDecoder) object(keys []string, read func(key string)) {
	if !d.expect('{') {
		return
	}
	if d.peek() == '}' {
		d.pos++
		return
	}
	var seen uint32
	for {
		name := d.memberName()
		if d.err != nil {
			return
		}
		i := indexOfKey(keys, name)
		if i < 0 {
			d.fail("a member that this object does not have")
			return
		}
		if seen&(1<<i) != 0 {
			d.fail("a member that comes twice")
			return
		}
		seen |= 1 << i
		read(keys[i])
		if d.err != nil || d.endOf('}') {
			return
		}
	}
}

func indexOfKey(keys []string, name []byte) int {
	for i, key := range keys {
		if string(name) == key {
			return i
		}
	}
	return -1
}

// array reads an array, and calls each for each of its elements, which reads the element.
func (d *jsonDecoder) array(each func(i int)) {
	if !d.expect('[') {
		return
	}
	if d.peek() == ']' {
		d.pos++
		return
	}
	for i := 0; ; i++ {
		each(i)
		if d.err != nil || d.endOf(']') {
			return
		}
	}
}

// endOf reads what follows a member or an element: a comma, which says that there is another, or the closing bracket,
// which ends the object or the array. It reports whether the list ended, and refuses anything else.
func (d *jsonDecoder) endOf(closing byte) bool {
	switch d.peek() {
	case ',':
		d.pos++
		return false
	case closing:
		d.pos++
		return true
	default:
		d.fail("expected a comma or the end of the list")
		return true
	}
}

// arraySize returns the number of bytes of the text of the array that starts at the position, from its bracket to its
// closing bracket. The array holds strings and nulls, so the first closing bracket outside of a string is its end.
func (d *jsonDecoder) arraySize() int {
	d.skipSpace()
	if d.pos >= len(d.data) || d.data[d.pos] != '[' {
		d.fail("expected an array")
		return 0
	}
	for p := d.pos + 1; p < len(d.data); p++ {
		switch d.data[p] {
		case '"':
			for p++; p < len(d.data) && d.data[p] != '"'; p++ {
				if d.data[p] == '\\' {
					p++
				}
			}
		case ']':
			return p - d.pos
		}
	}
	d.fail("an array does not end")
	return 0
}

func (d *jsonDecoder) skipSpace() {
	for d.pos < len(d.data) {
		switch d.data[d.pos] {
		case ' ', '\t', '\n', '\r':
			d.pos++
		default:
			return
		}
	}
}

// peek returns the next byte that is not a space, and zero at the end of the document.
func (d *jsonDecoder) peek() byte {
	d.skipSpace()
	if d.pos < len(d.data) {
		return d.data[d.pos]
	}
	return 0
}

func (d *jsonDecoder) expect(c byte) bool {
	if d.peek() != c {
		d.fail("expected " + string(c))
		return false
	}
	d.pos++
	return true
}

// memberName reads the name of a member and its colon. A name that has an escape is not the name of a member of a
// frame, so it is refused here.
func (d *jsonDecoder) memberName() []byte {
	if !d.expect('"') {
		return nil
	}
	start := d.pos
	for d.pos < len(d.data) && d.data[d.pos] != '"' {
		if d.data[d.pos] == '\\' || d.data[d.pos] < ' ' {
			d.fail("a member name has an escape or a control character")
			return nil
		}
		d.pos++
	}
	if d.pos >= len(d.data) {
		d.fail("a member name does not end")
		return nil
	}
	name := d.data[start:d.pos]
	d.pos++
	if !d.expect(':') {
		return nil
	}
	return name
}

// null reads the word null, and reports whether it was there.
func (d *jsonDecoder) null() bool {
	if d.peek() != 'n' {
		return false
	}
	if d.pos+len("null") > len(d.data) || string(d.data[d.pos:d.pos+len("null")]) != "null" {
		d.fail("expected null")
		return false
	}
	d.pos += len("null")
	return true
}

func (d *jsonDecoder) boolean() bool {
	d.skipSpace()
	for _, word := range [...]string{"true", "false"} {
		if d.pos+len(word) <= len(d.data) && string(d.data[d.pos:d.pos+len(word)]) == word {
			d.pos += len(word)
			return word == "true"
		}
	}
	d.fail("expected true or false")
	return false
}

// numberToken reads the text of a number, which is as JSON writes a number and nothing else.
func (d *jsonDecoder) numberToken() []byte {
	d.skipSpace()
	start, p := d.pos, d.pos
	if p < len(d.data) && d.data[p] == '-' {
		p++
	}
	switch {
	case p < len(d.data) && d.data[p] == '0':
		p++
	case p < len(d.data) && d.data[p] >= '1' && d.data[p] <= '9':
		p = skipDigits(d.data, p)
	default:
		d.fail("expected a number")
		return nil
	}
	if p < len(d.data) && d.data[p] == '.' {
		p = d.digitsAfter(p + 1)
	}
	if p < len(d.data) && (d.data[p] == 'e' || d.data[p] == 'E') {
		p++
		if p < len(d.data) && (d.data[p] == '+' || d.data[p] == '-') {
			p++
		}
		p = d.digitsAfter(p)
	}
	d.pos = p
	return d.data[start:p]
}

// digitsAfter skips the digits at p, which are at least one, and returns the position after them.
func (d *jsonDecoder) digitsAfter(p int) int {
	end := skipDigits(d.data, p)
	if end == p {
		d.pos = p
		d.fail("a number has no digits after its point or its exponent")
	}
	return end
}

func skipDigits(data []byte, p int) int {
	for p < len(data) && data[p] >= '0' && data[p] <= '9' {
		p++
	}
	return p
}

// maxIntDigits is the digits of MaxSafeInt, which no int or time of a frame has more of.
const maxIntDigits = 16

// integer reads a whole number as JSON writes one, with no fraction and no exponent, of at most 16 digits.
func (d *jsonDecoder) integer() int64 {
	token := d.numberToken()
	if d.err != nil {
		return 0
	}
	digits := token
	if token[0] == '-' {
		digits = token[1:]
	}
	if len(digits) > maxIntDigits {
		d.failRule(RuleSafeInt, "", NoRow, "an int or a time is beyond the range that a window holds")
		return 0
	}
	var n int64
	for _, c := range digits {
		if c < '0' || c > '9' {
			d.fail("a whole number is written with a fraction or an exponent")
			return 0
		}
		n = n*decimal + int64(c-'0')
	}
	if token[0] == '-' {
		return -n
	}
	return n
}

// safeInteger reads an int that is within MaxSafeInt, and refuses it by the rule when it is not.
func (d *jsonDecoder) safeInteger(rule Rule, role string, row int) int64 {
	n := d.integer()
	if d.err == nil && !safeInt(n) {
		d.failRule(rule, role, row, "an int or a time is beyond the range that a window holds")
	}
	return n
}

// unsigned reads a whole number from zero to max, and refuses it by the rule when it is outside.
func (d *jsonDecoder) unsigned(rule Rule, role string, row int, limit uint64) uint64 {
	n := d.integer()
	if d.err == nil && (n < 0 || uint64(n) > limit) {
		d.failRule(rule, role, row, "a code or a number is beyond what its column holds")
		return 0
	}
	return uint64(max(n, 0))
}

// unsigned32 reads a whole number from zero to MaxUint32.
func (d *jsonDecoder) unsigned32(rule Rule, role string, row int) uint32 {
	return uint32(d.unsigned(rule, role, row, math.MaxUint32)) //nolint:gosec // The number is at most MaxUint32.
}

// float reads a number, which is finite.
func (d *jsonDecoder) float(role string, row int) float64 {
	token := d.numberToken()
	if d.err != nil {
		return 0
	}
	x, err := strconv.ParseFloat(string(token), 64)
	if err != nil {
		// The token is a number as JSON writes it, so the one thing that it can fail by is its range.
		d.failRule(RuleNumber, role, row, "a number is beyond what a float64 holds")
		return 0
	}
	return x
}

// str reads a string as Go text.
func (d *jsonDecoder) str() string {
	d.scratch = d.stringInto(d.scratch[:0])
	return string(d.scratch)
}

// strWithin reads a string of at most limit bytes. It refuses the string where it passes the limit, before it copies
// the bytes that are over it, so that a text that is far too long costs what the limit allows.
func (d *jsonDecoder) strWithin(limit int) string {
	d.limited, d.limit = true, limit
	d.scratch = d.stringInto(d.scratch[:0])
	d.limited = false
	return string(d.scratch)
}

// subjectStr reads a text of a subject against what is left of its budget, and takes its length off it.
func (d *jsonDecoder) subjectStr() string {
	s := d.strWithin(d.textLeft)
	d.textLeft -= len(s)
	return s
}

// within reports whether dst, with n more bytes, is inside the limit of the string that is being read, and refuses the
// document when it is not.
func (d *jsonDecoder) within(dst []byte, n int) bool {
	if !d.limited || len(dst)+n <= d.limit {
		return true
	}
	d.failRule(RuleSubjectEntry, TableSubjects, NoRow, "the texts of a subject hold more bytes than the cap allows")
	return false
}

// stringInto reads a string and appends its bytes, with the escapes made, to dst.
func (d *jsonDecoder) stringInto(dst []byte) []byte {
	if !d.expect('"') {
		return dst
	}
	start := d.pos
	for d.pos < len(d.data) {
		switch c := d.data[d.pos]; {
		case c == '"':
			if !d.within(dst, d.pos-start) {
				return dst
			}
			dst = append(dst, d.data[start:d.pos]...)
			d.pos++
			return dst
		case c == '\\':
			if !d.within(dst, d.pos-start) {
				return dst
			}
			dst = append(dst, d.data[start:d.pos]...)
			d.pos++
			dst = d.escape(dst)
			if d.err != nil || !d.within(dst, 0) {
				return dst
			}
			start = d.pos
		case c < ' ':
			d.fail("a control character is in a string")
			return dst
		default:
			d.pos++
		}
	}
	d.fail("a string does not end")
	return dst
}

// escape reads the escape after a backslash and appends what it stands for.
func (d *jsonDecoder) escape(dst []byte) []byte {
	if d.pos >= len(d.data) {
		d.fail("an escape does not end")
		return dst
	}
	c := d.data[d.pos]
	d.pos++
	switch c {
	case '"', '\\', '/':
		return append(dst, c)
	case 'b':
		return append(dst, '\b')
	case 'f':
		return append(dst, '\f')
	case 'n':
		return append(dst, '\n')
	case 'r':
		return append(dst, '\r')
	case 't':
		return append(dst, '\t')
	case 'u':
		return utf8.AppendRune(dst, d.unicode())
	}
	d.fail("an escape that JSON does not have")
	return dst
}

// unicode reads the four hex digits of a \u escape, and the second escape of a pair of surrogates.
func (d *jsonDecoder) unicode() rune {
	r := d.hex4()
	if !utf16.IsSurrogate(r) {
		return r
	}
	if d.pos+1 < len(d.data) && d.data[d.pos] == '\\' && d.data[d.pos+1] == 'u' {
		d.pos += 2
		if pair := utf16.DecodeRune(r, d.hex4()); pair != utf8.RuneError {
			return pair
		}
	}
	d.fail("a surrogate in a string has no partner")
	return utf8.RuneError
}

func (d *jsonDecoder) hex4() rune {
	const digits = 4
	if d.pos+digits > len(d.data) {
		d.fail("an escape does not end")
		return 0
	}
	var r rune
	for _, c := range d.data[d.pos : d.pos+digits] {
		var v byte
		switch {
		case c >= '0' && c <= '9':
			v = c - '0'
		case c >= 'a' && c <= 'f':
			v = c - 'a' + decimal
		case c >= 'A' && c <= 'F':
			v = c - 'A' + decimal
		default:
			d.fail("an escape has a digit that is not hexadecimal")
			return 0
		}
		r = r<<digits | rune(v)
	}
	d.pos += digits
	return r
}
