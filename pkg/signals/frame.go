package signals

import "github.com/omniviewdev/plugin-sdk/pkg/signals/unit"

// Frame is one answer of a signal: a list of fields of equal length, and what the frame says about itself. Rows are
// aligned by index, so row i of a frame is element i of each of its fields.
//
// A frame holds its data in typed columns, and the wire holds the same bytes, so encoding a frame copies nothing. A
// built frame is immutable by convention: no method changes it, and a reader of a frame that is shared with other
// readers must not change what it holds. The builder is the way to make one, and Validate is the check that every
// reader of a frame from another process runs first.
//
// A frame of a status that is not ok holds no data: it has its kind and status and no fields. An answer that holds
// nothing has its fields and no rows.
type Frame struct {
	// Meta is what the frame says about itself.
	Meta Meta
	// Rows is the number of rows. Every column has this many elements, so that a decoder allocates once and checks
	// every column against it.
	Rows int
	// Fields are the columns of the frame. Their set, their order and their types are fixed by the frame's kind.
	Fields []Field
}

// Grid is the time column of a series whose points are a fixed step apart: the time of row i is From + i*Step, in
// microseconds, and nothing is stored for a point. A Step of zero means that no grid is there.
type Grid struct {
	From int64
	Step int64
}

// Field is a column of a frame: what it is called and the values that it holds. A field holds its values in the one
// representation that its type has, and every other representation of it is empty:
//
//   - time: Times, or Grid when its step is not zero.
//   - number: Numbers.
//   - int: Ints.
//   - string: Blob, which holds every value one after another, and Offsets, which has one more entry than the frame has
//     rows. Value i is Blob[Offsets[i]:Offsets[i+1]], and Bytes returns it.
//   - bool: Bits, a bit set.
//   - enum: Codes. A code is the 1-based position of a word in a vocabulary, and 0 is unknown. A severity is its
//     severity.Rank.
//   - subject and source: Refs, the numbers of entries of the tables of the frame's Meta.
//
// A bit set holds bit i in bit i%8 of byte i/8, least significant bit first, and its bits after the last row are zero.
// Valid is the bit set of the rows that have a value, and nil means that every row has one. A null holds the zero value
// of its type in its place, so that frames that hold the same data hold the same bytes.
type Field struct {
	// Name is the name of the field. It is unique in its frame, and not empty. The name of the value field of a series
	// or numeric frame is the id of its signal.
	Name string
	// Display is the name for people, and is optional.
	Display string
	// Type is the type of the field's values.
	Type FieldType
	// Unit is the unit of the values of a number or int field, which is unit.None for a value that has none. Fields of
	// other types have no unit.
	Unit unit.ID
	// Labels describe the series that the value field of a series frame holds. No other field has labels.
	Labels []Label

	// Valid says which rows have a value. Nil means every row does.
	Valid []byte

	// Times are the times of a time field that is not on a grid, in microseconds since the Unix epoch, UTC.
	Times []int64
	// Grid is the time column of a time field that is on a grid, and has Times empty.
	Grid Grid
	// Numbers are the values of a number field.
	Numbers []float64
	// Ints are the values of an int field.
	Ints []int64
	// Blob holds the values of a string field one after another.
	Blob []byte
	// Offsets are where the values of a string field start in Blob, and the last is where the last one ends.
	Offsets []uint32
	// Bits are the values of a bool field.
	Bits []byte
	// Codes are the values of an enum field.
	Codes []uint16
	// Refs are the values of a subject field or a source field.
	Refs []uint32
}

// OnGrid reports whether the field is a time field on a grid.
func (f *Field) OnGrid() bool { return f.Grid.Step > 0 }

// IsNull reports whether row i has no value.
func (f *Field) IsNull(i int) bool { return f.Valid != nil && !bitSet(f.Valid, i) }

// TimeAt returns the time of row i of a time field, in microseconds, whether the field is on a grid or not.
func (f *Field) TimeAt(i int) int64 {
	if f.Grid.Step > 0 {
		return f.Grid.From + int64(i)*f.Grid.Step
	}
	return f.Times[i]
}

// Bytes returns the value of row i of a string field. It is a view of Blob and is not copied, so it must not be
// changed, and it stays as long as the frame does.
func (f *Field) Bytes(i int) []byte { return f.Blob[f.Offsets[i]:f.Offsets[i+1]] }

// Bool returns the value of row i of a bool field.
func (f *Field) Bool(i int) bool { return bitSet(f.Bits, i) }

const (
	bitShift    = 3
	bitsPerByte = 1 << bitShift
	bitMask     = bitsPerByte - 1
)

// bitSet reports whether bit i of the bit set is set.
func bitSet(bits []byte, i int) bool { return bits[i>>bitShift]&(1<<(i&bitMask)) != 0 }

// bitBytes returns the length in bytes of a bit set of rows bits.
func bitBytes(rows int) int { return (rows + bitMask) >> bitShift }
