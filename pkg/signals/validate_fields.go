package signals

import (
	"math"

	"github.com/omniviewdev/plugin-sdk/pkg/signals/unit"
)

// checkFields checks the fields of a frame, and then the values that they hold.
func (v *validator) checkFields(session known) *Error {
	f := &v.f
	v.setRanges()
	if f.Meta.Status != StatusOK {
		if f.Rows != 0 || len(f.Fields) != 0 {
			return refuseFrame(RuleNoData, "a frame whose status is not ok holds rows or fields")
		}
		return nil
	}
	for i := range f.Fields {
		if err := v.checkShape(i); err != nil {
			return err
		}
	}
	if err := v.checkFieldSet(); err != nil {
		return err
	}
	for i := range f.Fields {
		if err := v.checkValues(i, session); err != nil {
			return err
		}
	}
	return nil
}

// setRanges sets the numbers that the frame's own tables hold. A query frame's tables are numbered from 0, and a
// stream frame's from the number of its first entry. How the entries are numbered is checked with the tables.
func (v *validator) setRanges() {
	m := &v.f.Meta
	v.subjects = entryRange{count: u32(len(m.Subjects))}
	v.sources = entryRange{count: u32(len(m.Sources))}
	if v.stream {
		if len(m.Subjects) > 0 {
			v.subjects.first = m.Subjects[0].N
		}
		if len(m.Sources) > 0 {
			v.sources.first = m.Sources[0].N
		}
	}
}

// checkShape checks field i by itself: its name, its type and the shape of its columns.
func (v *validator) checkShape(i int) *Error {
	f := &v.f.Fields[i]
	role := v.role(i)
	if err := v.checkName(i, f, role); err != nil {
		return err
	}
	if f.Type.Code() == 0 {
		return refuse(RuleFieldType, role, NoRow, "the type of the field is not a field type")
	}
	if err := checkColumns(f, v.f.Rows, role); err != nil {
		return err
	}
	if f.Valid != nil {
		if err := checkValidity(f, v.f.Rows, role); err != nil {
			return err
		}
	}
	if f.Type == TypeString {
		return checkOffsets(f, role)
	}
	return nil
}

func (v *validator) checkName(i int, f *Field, role string) *Error {
	if f.Name == "" {
		return refuse(RuleFieldName, role, NoRow, "the name of the field is empty")
	}
	if err := refuseProviderText(RuleFieldName, role, "the name of the field", f.Name, MaxNameBytes); err != nil {
		return err
	}
	for j := range i {
		if v.f.Fields[j].Name == f.Name {
			return refuse(RuleFieldName, role, NoRow, "the name of the field is the name of another field")
		}
	}
	return refuseProviderText(RuleDisplay, role, "the display name of the field", f.Display, MaxDisplayBytes)
}

// The representations of a field's values, which each have a column of their own.
const (
	repTimes = iota
	repNumbers
	repInts
	repBlob
	repOffsets
	repBits
	repCodes
	repRefs
	representations
)

// columnLens holds the length of each representation of a field's values.
type columnLens [representations]int

// checkColumns checks that a field holds values in the representation of its type, as many as the frame has rows, and
// in no other.
func checkColumns(f *Field, rows int, role string) *Error {
	if f.Grid != (Grid{}) && (f.Type != TypeTime || f.Grid.Step <= 0) {
		return refuse(RuleColumn, role, NoRow, "a field that is not on a grid has a grid")
	}
	want := wantLens(f, rows)
	have := columnLens{
		repTimes: len(f.Times), repNumbers: len(f.Numbers), repInts: len(f.Ints), repBlob: len(f.Blob),
		repOffsets: len(f.Offsets), repBits: len(f.Bits), repCodes: len(f.Codes), repRefs: len(f.Refs),
	}
	for rep, n := range want {
		switch {
		case have[rep] == n:
		case n == 0:
			return refuse(RuleColumn, role, NoRow, "the field holds values that its type does not have")
		default:
			return refuse(RuleColumn, role, NoRow, "the field does not have as many values as the frame has rows")
		}
	}
	if f.Type == TypeBool && strayBits(f.Bits, rows) {
		return refuse(RuleColumn, role, NoRow, "the bits of the field have a bit set after the last row")
	}
	return nil
}

// wantLens returns the lengths that the columns of a field have for a frame of rows rows. A blob has any length.
func wantLens(f *Field, rows int) columnLens {
	var want columnLens
	switch f.Type {
	case TypeTime:
		if f.Grid.Step <= 0 {
			want[repTimes] = rows
		}
	case TypeNumber:
		want[repNumbers] = rows
	case TypeInt:
		want[repInts] = rows
	case TypeString:
		want[repBlob], want[repOffsets] = len(f.Blob), rows+1
	case TypeBool:
		want[repBits] = bitBytes(rows)
	case TypeEnum:
		want[repCodes] = rows
	case TypeSubject, TypeSource:
		want[repRefs] = rows
	}
	return want
}

// strayBits reports whether a bit set of rows bits has a bit set after the last of them.
func strayBits(bits []byte, rows int) bool {
	return rows&bitMask != 0 && bits[len(bits)-1]>>(rows&bitMask) != 0
}

func checkValidity(f *Field, rows int, role string) *Error {
	if len(f.Valid) != bitBytes(rows) {
		return refuse(RuleValidity, role, NoRow, "the validity bits of the field are not as many as the rows need")
	}
	if strayBits(f.Valid, rows) {
		return refuse(RuleValidity, role, NoRow, "the validity bits of the field have a bit set after the last row")
	}
	return nil
}

// checkOffsets checks that the offsets of a string field start at zero, never go back and end at the end of the blob.
func checkOffsets(f *Field, role string) *Error {
	offsets := f.Offsets
	if offsets[0] != 0 || int64(offsets[len(offsets)-1]) != int64(len(f.Blob)) {
		return refuse(RuleOffsets, role, NoRow, "the offsets of the field do not span its blob")
	}
	for i := 1; i < len(offsets); i++ {
		if offsets[i] < offsets[i-1] {
			return refuse(RuleOffsets, role, i-1, "the offsets of the field go back")
		}
	}
	return nil
}

// checkFieldSet checks that a frame has exactly the fields of its kind, in order, with its types.
func (v *validator) checkFieldSet() *Error {
	s := &v.schema
	if len(v.f.Fields) != s.n {
		return refuseFrame(RuleFields, "the frame does not have the number of fields that its kind has")
	}
	for i := range s.n {
		spec, f := &s.fields[i], &v.f.Fields[i]
		if (!spec.signal && f.Name != spec.role) || f.Type != spec.typ {
			return refuse(RuleFields, spec.role, NoRow, "the field is not the field that its place in the kind has")
		}
	}
	return nil
}

// checkValues checks the unit, the labels and the values of field i.
func (v *validator) checkValues(i int, session known) *Error {
	f, spec := &v.f.Fields[i], &v.schema.fields[i]
	if err := checkUnit(f, spec); err != nil {
		return err
	}
	if err := checkLabels(f, spec); err != nil {
		return err
	}
	switch f.Type {
	case TypeTime:
		return v.checkTimes(f, spec)
	case TypeNumber:
		return checkNumbers(f, spec)
	case TypeInt:
		return checkInts(f, spec, f.Ints)
	case TypeString:
		return checkStrings(f, spec)
	case TypeBool:
		return checkBools(f, spec, v.f.Rows)
	case TypeEnum:
		return checkCodes(f, spec)
	case TypeSubject, TypeSource:
		return v.checkRefs(f, spec, session)
	}
	return nil
}

func checkUnit(f *Field, spec *fieldSpec) *Error {
	if !spec.unit {
		if f.Unit != "" {
			return refuse(RuleUnit, spec.role, NoRow, "a field that is not a number or an int has a unit")
		}
		return nil
	}
	if !unit.Valid(f.Unit) {
		return refuse(RuleUnit, spec.role, NoRow, "the unit of the field is not in the registry of units")
	}
	return nil
}

func checkLabels(f *Field, spec *fieldSpec) *Error {
	if !spec.labels {
		if len(f.Labels) > 0 {
			return refuse(RuleLabels, spec.role, NoRow, "a field that is not the value field of a series frame has labels")
		}
		return nil
	}
	if problem := labelsProblem(f.Labels, MaxLabelKeyBytes, MaxLabelValueBytes); problem != "" {
		return refuse(RuleLabels, spec.role, NoRow, problem)
	}
	return nil
}

// nullFault returns an Error for a null of a field that may hold none, or one that holds more than the zero value in
// its place, which is zero when its slot is.
func nullFault(spec *fieldSpec, row int, zero bool) *Error {
	if !spec.null {
		return refuse(RuleNull, spec.role, row, "the field has a null, which it may not")
	}
	if !zero {
		return refuse(RuleNull, spec.role, row, "a null holds a value in its place and not the zero value")
	}
	return nil
}

// checkTimes checks the values of a time field. Only the time field of a series is on a grid, which its kind checks.
func (v *validator) checkTimes(f *Field, spec *fieldSpec) *Error {
	if f.OnGrid() {
		if v.schema.kind != KindSeries || spec.role != roleTime {
			return refuse(RuleGrid, spec.role, NoRow, "a field that is not the time field of a series is on a grid")
		}
		return nil
	}
	return checkInts(f, spec, f.Times)
}

// checkInts checks the values of an int field or of a time field that is not on a grid.
func checkInts(f *Field, spec *fieldSpec, values []int64) *Error {
	for i, x := range values {
		if f.IsNull(i) {
			if err := nullFault(spec, i, x == 0); err != nil {
				return err
			}
			continue
		}
		if !safeInt(x) {
			return refuse(RuleSafeInt, spec.role, i, "an int or a time is beyond the range that a window holds")
		}
	}
	return nil
}

func checkNumbers(f *Field, spec *fieldSpec) *Error {
	for i, x := range f.Numbers {
		if f.IsNull(i) {
			if err := nullFault(spec, i, math.Float64bits(x) == 0); err != nil {
				return err
			}
			continue
		}
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return refuse(RuleNumber, spec.role, i, "a number is NaN or infinite, and a gap is a null")
		}
	}
	return nil
}

// checkStrings checks the length of each value of a string field, and the bytes of the values of the field that holds
// log bodies, which are held to the log body rule (LogBodyChange). The other string fields are checked by their
// offsets, which is all that they read of the blob. A body is read once, where its length is checked, and nothing is
// copied.
func checkStrings(f *Field, spec *fieldSpec) *Error {
	offsets := f.Offsets
	for i := range len(offsets) - 1 {
		length := offsets[i+1] - offsets[i]
		if f.IsNull(i) {
			if err := nullFault(spec, i, length == 0); err != nil {
				return err
			}
			continue
		}
		if length > spec.bytes {
			return refuse(RuleStringBytes, spec.role, i, "a value is longer than its cap")
		}
		if spec.body {
			if body := f.Blob[offsets[i]:offsets[i+1]]; LogBodyChange(body) != len(body) {
				return refuse(RuleLogBody, spec.role, i, "a log body is not UTF-8 or holds a character or a sequence that "+
					"the log body rule refuses")
			}
		}
	}
	return nil
}

// checkBools checks the nulls of a bool field, which are all that it can get wrong.
func checkBools(f *Field, spec *fieldSpec, rows int) *Error {
	if f.Valid == nil {
		return nil
	}
	for i := range rows {
		if f.IsNull(i) {
			if err := nullFault(spec, i, !f.Bool(i)); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkCodes(f *Field, spec *fieldSpec) *Error {
	for i, code := range f.Codes {
		if f.IsNull(i) {
			if err := nullFault(spec, i, code == 0); err != nil {
				return err
			}
			continue
		}
		if code == 0 || int(code) > spec.codes {
			return refuse(RuleEnum, spec.role, i, "a code is not the code of a word of the field's vocabulary")
		}
	}
	return nil
}

// checkRefs checks that every row of a subject field or a source field names an entry that a table holds.
func (v *validator) checkRefs(f *Field, spec *fieldSpec, session known) *Error {
	source := f.Type == TypeSource
	for i, n := range f.Refs {
		if f.IsNull(i) {
			if err := nullFault(spec, i, n == 0); err != nil {
				return err
			}
			continue
		}
		switch {
		case source && !v.hasSource(session, n):
			return refuse(RuleSourceRef, spec.role, i, "a row names a log source that no table holds")
		case !source && !v.hasSubject(session, n):
			return refuse(RuleSubjectRef, spec.role, i, "a row names a subject that no table holds")
		}
	}
	return nil
}
