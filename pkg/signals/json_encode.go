package signals

import (
	"math"
	"slices"
	"strconv"
	"unicode/utf8"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// AppendJSON appends the window JSON of the frame to dst and returns the extended slice, which is how the host sends
// a frame to a window (see the description at the top of json.go). It writes the whole frame in one pass over its
// columns, with no object for a row and no reflection, and a series on a grid writes no time for a row.
//
// The frame is one that Validate accepts, or that a builder made. A frame that is not has at worst columns that do
// not fit its rows, and then AppendJSON returns an *Error and dst as it was, and never panics. An error is also the
// answer for a number that is NaN or infinite, and for an int, a time or a window that is beyond MaxSafeInt, because
// JSON cannot say a number that is not finite and a window cannot hold an integer that is not exact: a value is never
// turned into a string.
//
// Text that is not UTF-8 is replaced, one U+FFFD for each byte that does not belong to a character, in the values of
// string columns and in the text of the meta, and the cause CauseUTF8 is added to the frame's truncation in the
// document. The frame itself is not changed.
func (f Frame) AppendJSON(dst []byte) ([]byte, error) {
	s, _ := schemaOf(f.Meta.Kind)
	if err := checkEncodable(&f, &s); err != nil {
		return dst, err
	}
	e := jsonEncoder{dst: dst}
	e.frame(&f, &s)
	if e.err != nil {
		return dst, e.err
	}
	return e.dst, nil
}

// checkEncodable checks that the columns of every field fit the rows, so that the encoder indexes nothing that is not
// there.
func checkEncodable(f *Frame, s *schema) *Error {
	if f.Rows < 0 {
		return refuseFrame(RuleRows, "the frame has a count of rows below zero")
	}
	for i := range f.Fields {
		field, role := &f.Fields[i], s.roleAt(i)
		if err := checkColumns(field, f.Rows, role); err != nil {
			return err
		}
		if field.Valid != nil {
			if err := checkValidity(field, f.Rows, role); err != nil {
				return err
			}
		}
		if field.Type == TypeString {
			if err := checkOffsets(field, role); err != nil {
				return err
			}
		}
	}
	return nil
}

// jsonEncoder writes a frame. It keeps the first refusal and goes on, as a builder does, so that the writing needs no
// check of its own, and it remembers whether it replaced text that was not UTF-8.
type jsonEncoder struct {
	dst      []byte
	repaired bool
	err      *Error
}

func (e *jsonEncoder) fail(rule Rule, field string, row int, detail string) {
	if e.err == nil {
		e.err = refuse(rule, field, row, detail)
	}
}

// sep writes the comma that a member or an element needs, which is every one but the first of an object or an array.
func (e *jsonEncoder) sep() {
	if n := len(e.dst); n > 0 {
		if last := e.dst[n-1]; last != '{' && last != '[' {
			e.dst = append(e.dst, ',')
		}
	}
}

// key writes the name of a member, which is one of the constants of json.go and needs no escape, and its colon.
func (e *jsonEncoder) key(name string) {
	e.sep()
	e.dst = append(e.dst, '"')
	e.dst = append(e.dst, name...)
	e.dst = append(e.dst, '"', ':')
}

// text writes a string, with its bytes that are not UTF-8 replaced.
func (e *jsonEncoder) text(s string) { appendText(e, s) }

// appendText writes a string or a value of a string column.
func appendText[S ~string | ~[]byte](e *jsonEncoder, src S) {
	var repaired bool
	e.dst, repaired = appendString(e.dst, src)
	e.repaired = e.repaired || repaired
}

// integer writes an int that is within MaxSafeInt, and refuses it by the rule when it is not.
func (e *jsonEncoder) integer(x int64, rule Rule, field string, row int, detail string) {
	if !safeInt(x) {
		e.fail(rule, field, row, detail)
		return
	}
	e.dst = strconv.AppendInt(e.dst, x, decimal)
}

func (e *jsonEncoder) frame(f *Frame, s *schema) {
	e.dst = append(e.dst, '{')
	e.key(jsonKind)
	e.text(string(f.Meta.Kind))
	e.key(jsonVersion)
	e.dst = append(e.dst, '[')
	e.dst = strconv.AppendInt(e.dst, int64(f.Meta.Version.Major), decimal)
	e.dst = append(e.dst, ',')
	e.dst = strconv.AppendInt(e.dst, int64(f.Meta.Version.Minor), decimal)
	e.dst = append(e.dst, ']')
	e.key(jsonRows)
	e.dst = strconv.AppendInt(e.dst, int64(f.Rows), decimal)
	e.key(jsonFields)
	e.dst = append(e.dst, '[')
	for i := range f.Fields {
		if e.err != nil {
			return
		}
		e.sep()
		e.field(&f.Fields[i], f.Rows, s.roleAt(i))
	}
	e.dst = append(e.dst, ']')
	e.meta(f)
	e.dst = append(e.dst, '}')
}

func (e *jsonEncoder) field(f *Field, rows int, role string) {
	e.dst = append(e.dst, '{')
	e.key(jsonName)
	e.text(f.Name)
	if f.Display != "" {
		e.key(jsonDisplay)
		e.text(f.Display)
	}
	e.key(jsonType)
	e.text(string(f.Type))
	if f.Unit != "" {
		e.key(jsonUnit)
		e.text(string(f.Unit))
	}
	if len(f.Labels) > 0 {
		e.key(jsonLabels)
		e.labels(f.Labels)
	}
	e.column(f, rows, role)
	e.dst = append(e.dst, '}')
}

// labels writes labels as [key,value] pairs.
func (e *jsonEncoder) labels(labels []Label) {
	e.dst = append(e.dst, '[')
	for i := range labels {
		e.sep()
		e.dst = append(e.dst, '[')
		e.text(labels[i].Key)
		e.dst = append(e.dst, ',')
		e.text(labels[i].Value)
		e.dst = append(e.dst, ']')
	}
	e.dst = append(e.dst, ']')
}

// column writes the one column that the type of the field has.
func (e *jsonEncoder) column(f *Field, rows int, role string) {
	switch f.Type {
	case TypeTime:
		e.timeColumn(f, rows, role)
	case TypeNumber:
		e.key(jsonValues)
		e.array(f, rows, func(i int) { e.number(f.Numbers[i], role, i) })
	case TypeInt:
		e.key(jsonValues)
		e.array(f, rows, func(i int) {
			e.integer(f.Ints[i], RuleSafeInt, role, i, "an int is beyond the range that a window holds")
		})
	case TypeString:
		e.key(jsonValues)
		e.array(f, rows, func(i int) { appendText(e, f.Bytes(i)) })
	case TypeBool:
		e.key(jsonValues)
		e.array(f, rows, func(i int) { e.dst = strconv.AppendBool(e.dst, f.Bool(i)) })
	case TypeEnum:
		e.key(jsonValues)
		e.array(f, rows, func(i int) { e.dst = strconv.AppendUint(e.dst, uint64(f.Codes[i]), decimal) })
	case TypeSubject, TypeSource:
		e.key(jsonValues)
		e.array(f, rows, func(i int) { e.dst = strconv.AppendUint(e.dst, uint64(f.Refs[i]), decimal) })
	}
}

// array writes the values of a column, one for each row, and null for a row that has none. The element is written by
// value, which is not called for a null.
func (e *jsonEncoder) array(f *Field, rows int, value func(i int)) {
	e.dst = append(e.dst, '[')
	for i := range rows {
		if i > 0 {
			e.dst = append(e.dst, ',')
		}
		if f.IsNull(i) {
			e.dst = append(e.dst, "null"...)
			continue
		}
		if value(i); e.err != nil {
			return
		}
	}
	e.dst = append(e.dst, ']')
}

// timeColumn writes a time field as its grid, or as the steps of its times.
func (e *jsonEncoder) timeColumn(f *Field, rows int, role string) {
	if f.OnGrid() {
		e.key(jsonGrid)
		e.dst = append(e.dst, '[')
		e.integer(f.Grid.From, RuleSafeInt, role, NoRow, "the grid starts beyond the range that a window holds")
		e.dst = append(e.dst, ',')
		e.integer(f.Grid.Step, RuleSafeInt, role, NoRow, "the step of the grid is beyond the range that a window holds")
		e.dst = append(e.dst, ']')
		return
	}
	e.key(jsonDeltas)
	var at int64
	e.array(f, rows, func(i int) {
		t := f.Times[i]
		if !safeInt(t) {
			e.fail(RuleSafeInt, role, i, "a time is beyond the range that a window holds")
			return
		}
		step := t - at
		if step > MaxSafeInt || step < -MaxSafeInt {
			e.fail(RuleSafeInt, role, i, "two times are further apart than a window holds")
			return
		}
		e.dst = strconv.AppendInt(e.dst, step, decimal)
		at = t
	})
}

func (e *jsonEncoder) number(x float64, role string, row int) {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		e.fail(RuleNumber, role, row, "a number is NaN or infinite, and a gap is a null")
		return
	}
	e.dst = appendNumber(e.dst, x)
}

// The magnitudes that are written in full. A number below the first or at the second is written with an exponent,
// which is the shorter text for one that has many digits that are zero, and the same rule that the standard library's
// encoder follows.
const (
	smallestPlain = 1e-6
	largestPlain  = 1e21
	float64Bits   = 64
)

// appendNumber appends the shortest text that parses back to x, which is finite: the fewest digits that read back to
// the same float, written in full for the magnitudes that a metric has. The in-full form is shorter than the form
// that strconv's 'g' picks for a value of a million or more, such as the bytes of a memory metric, where 'g' writes
// 1.34217728e+08 and this writes 134217728.
func appendNumber(dst []byte, x float64) []byte {
	format := byte('f')
	if abs := math.Abs(x); abs != 0 && (abs < smallestPlain || abs >= largestPlain) {
		format = 'e'
	}
	dst = strconv.AppendFloat(dst, x, format, -1, float64Bits)
	if format == 'e' {
		// Go writes an exponent with two digits at least, and JSON needs one: e-09 is e-9.
		const exponentDigits = 4
		if n := len(dst); n >= exponentDigits && dst[n-4] == 'e' && dst[n-3] == '-' && dst[n-2] == '0' {
			dst[n-2] = dst[n-1]
			dst = dst[:n-1]
		}
	}
	return dst
}

// The characters of a JSON string that are written as an escape, and the digits of the escape of a control character.
const hexDigits = "0123456789abcdef"

// appendString appends src as a JSON string. It escapes the quote, the backslash and the characters below U+0020, and
// nothing else, and it replaces each byte that does not belong to a UTF-8 character with U+FFFD, which it reports. The
// replacement is the one that a range over a string sees, and the one of the builder's text.
func appendString[S ~string | ~[]byte](dst []byte, src S) ([]byte, bool) {
	repaired := false
	dst = append(dst, '"')
	start := 0
	run := 0 // how many characters in a row need no look
	for i := 0; i < len(src); {
		b := src[i]
		if b >= utf8.RuneSelf {
			run = 0
			// Only the few bytes of one character are made a string, so that it is kept on the stack.
			n := min(len(src)-i, utf8.UTFMax)
			r, size := utf8.DecodeRuneInString(string(src[i : i+n]))
			if r == utf8.RuneError && size == 1 {
				dst = append(dst, src[start:i]...)
				dst = utf8.AppendRune(dst, utf8.RuneError)
				repaired = true
				start = i + size
			}
			i += size
			continue
		}
		if b >= ' ' && b != '"' && b != '\\' {
			i++
			if run++; run == wordBytes {
				i += plainJSON(src[i:])
				run = 0
			}
			continue
		}
		dst = append(dst, src[start:i]...)
		dst = appendEscape(dst, b)
		i++
		start, run = i, 0
	}
	dst = append(dst, src[start:]...)
	return append(dst, '"'), repaired
}

// appendEscape appends the escape of a byte that a string may not hold as it is: the quote, the backslash and a control
// character, which is written as short as JSON allows.
func appendEscape(dst []byte, b byte) []byte {
	switch b {
	case '"', '\\':
		return append(dst, '\\', b)
	case '\b':
		return append(dst, '\\', 'b')
	case '\t':
		return append(dst, '\\', 't')
	case '\n':
		return append(dst, '\\', 'n')
	case '\f':
		return append(dst, '\\', 'f')
	case '\r':
		return append(dst, '\\', 'r')
	default:
		const nibble = 4
		return append(dst, '\\', 'u', '0', '0', hexDigits[b>>nibble], hexDigits[b&(1<<nibble-1)])
	}
}

// meta writes what the frame says of itself. Its truncation is last, because it says whether the encoder replaced text.
func (e *jsonEncoder) meta(f *Frame) {
	m := &f.Meta
	e.key(jsonMeta)
	e.dst = append(e.dst, '{')
	e.key(metaStatus)
	e.text(string(m.Status))
	if m.Message != "" {
		e.key(metaMessage)
		e.text(m.Message)
	}
	if m.Source != (Source{}) {
		e.key(metaSource)
		e.source(&m.Source)
	}
	if len(m.Subjects) > 0 {
		e.key(metaSubjects)
		e.subjects(m.Subjects)
	}
	if len(m.Sources) > 0 {
		e.key(metaSources)
		e.sources(m.Sources)
	}
	if m.Window != nil {
		e.key(metaWindow)
		e.window(m.Window)
	}
	if m.ObservedAt != nil {
		e.key(metaObservedAt)
		e.integer(*m.ObservedAt, RuleObservedAt, "", NoRow, "the observed time is beyond the range that a window holds")
	}
	if m.IdentityScope != "" {
		e.key(metaIdentityScope)
		e.text(string(m.IdentityScope))
	}
	if m.Seq != nil {
		e.key(metaSeq)
		e.sequence(*m.Seq)
	}
	e.truncation(m.Truncated)
	e.dst = append(e.dst, '}')
}

// sequence writes the number of a stream frame in its session, which is a uint64 and so is held to the same range as
// an int.
func (e *jsonEncoder) sequence(seq uint64) {
	if seq > MaxSafeInt {
		e.fail(RuleSafeInt, "", NoRow, "the sequence number is beyond the range that a window holds")
		return
	}
	e.dst = strconv.AppendUint(e.dst, seq, decimal)
}

func (e *jsonEncoder) source(s *Source) {
	e.dst = append(e.dst, '{')
	for _, member := range [...]struct{ key, value string }{
		{metaPluginID, s.PluginID}, {metaConnectionID, s.ConnectionID}, {metaProviderID, s.ProviderID},
		{metaDatasourceUID, s.DatasourceUID}, {metaDatasourceKind, s.DatasourceKind},
	} {
		if member.value != "" {
			e.key(member.key)
			e.text(member.value)
		}
	}
	if s.Native {
		e.key(metaNative)
		e.dst = append(e.dst, "true"...)
	}
	e.dst = append(e.dst, '}')
}

func (e *jsonEncoder) window(w *Window) {
	e.dst = append(e.dst, '{')
	e.key(metaFrom)
	e.integer(w.From, RuleWindow, "", NoRow, "the window is beyond the range that a window holds")
	e.key(metaTo)
	e.integer(w.To, RuleWindow, "", NoRow, "the window is beyond the range that a window holds")
	if w.Step != 0 {
		e.key(metaStep)
		e.integer(w.Step, RuleWindow, "", NoRow, "the window is beyond the range that a window holds")
	}
	e.dst = append(e.dst, '}')
}

// truncation writes the truncation, with the cause utf8 added when the encoder replaced text. It writes nothing for a
// frame that is not truncated.
func (e *jsonEncoder) truncation(t Truncation) {
	causes, truncated := t.Causes, t.Truncated
	if e.repaired {
		truncated = true
		if !slices.Contains(causes, CauseUTF8) {
			causes = Cut(append(slices.Clone(causes), CauseUTF8)...).Causes
		}
	}
	if !truncated && len(causes) == 0 {
		return
	}
	e.key(metaTruncated)
	e.dst = append(e.dst, '{')
	e.key(metaTruncated)
	e.dst = strconv.AppendBool(e.dst, truncated)
	e.key(metaCauses)
	e.dst = append(e.dst, '[')
	for _, cause := range causes {
		e.sep()
		e.text(string(cause))
	}
	e.dst = append(e.dst, ']', '}')
}

func (e *jsonEncoder) subjects(entries []SubjectEntry) {
	e.dst = append(e.dst, '[')
	for i := range entries {
		entry := &entries[i]
		e.sep()
		e.dst = append(e.dst, '{')
		e.key(metaN)
		e.dst = strconv.AppendUint(e.dst, uint64(entry.N), decimal)
		e.key(metaPluginID)
		e.text(entry.PluginID)
		e.key(metaRoute)
		e.dst = append(e.dst, '{')
		e.key(metaConnection)
		e.text(entry.Subject.Route.Connection)
		e.dst = append(e.dst, '}')
		if ref := entry.Subject.Reference; ref != nil {
			e.key(metaReference)
			e.reference(ref)
		}
		if part := entry.Subject.Part; part != nil {
			e.key(metaPart)
			e.dst = append(e.dst, '{')
			e.key(metaKind)
			e.text(part.Kind)
			e.key(metaName)
			e.text(part.Name)
			e.dst = append(e.dst, '}')
		}
		if entry.AddressKey != "" {
			e.key(metaAddressKey)
			e.text(entry.AddressKey)
		}
		e.dst = append(e.dst, '}')
	}
	e.dst = append(e.dst, ']')
}

func (e *jsonEncoder) reference(r *resourcev2.ResourceReference) {
	a := &r.Address
	e.dst = append(e.dst, '{')
	e.key(metaAddress)
	e.dst = append(e.dst, '{')
	for _, member := range [...]struct{ key, value string }{
		{metaProvider, a.Provider}, {metaAuthority, a.Authority}, {metaType, a.Type},
	} {
		e.key(member.key)
		e.text(member.value)
	}
	e.key(metaScope)
	e.dst = append(e.dst, '[')
	for i := range a.Scope {
		e.sep()
		e.dst = append(e.dst, '{')
		e.key(metaDimension)
		e.text(a.Scope[i].Dimension)
		e.key(metaValue)
		e.text(a.Scope[i].Value)
		e.dst = append(e.dst, '}')
	}
	e.dst = append(e.dst, ']')
	e.key(metaID)
	e.text(a.ID)
	e.dst = append(e.dst, '}')
	if r.Incarnation != nil {
		e.key(metaIncarnate)
		e.text(*r.Incarnation)
	}
	e.dst = append(e.dst, '}')
}

func (e *jsonEncoder) sources(entries []SourceEntry) {
	e.dst = append(e.dst, '[')
	for i := range entries {
		entry := &entries[i]
		e.sep()
		e.dst = append(e.dst, '{')
		e.key(metaN)
		e.dst = strconv.AppendUint(e.dst, uint64(entry.N), decimal)
		e.key(metaID)
		e.text(entry.ID)
		e.key(metaSubject)
		e.dst = strconv.AppendUint(e.dst, uint64(entry.Subject), decimal)
		if len(entry.Labels) > 0 {
			e.key(metaLabels)
			e.labels(entry.Labels)
		}
		if entry.TimesAreSource {
			e.key(metaTimesAreSource)
			e.dst = append(e.dst, "true"...)
		}
		e.dst = append(e.dst, '}')
	}
	e.dst = append(e.dst, ']')
}
