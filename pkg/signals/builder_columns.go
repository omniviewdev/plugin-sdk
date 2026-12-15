package signals

// fullByte is a byte of a validity bit set whose rows all have a value.
const fullByte = 0xFF

// bitset is a bit set that grows by a bit at a time, least significant bit first.
type bitset struct {
	bits []byte
	n    int
}

// size makes room for rows bits.
func (s *bitset) size(rows int) {
	if rows > 0 {
		s.bits = make([]byte, 0, bitBytes(rows))
	}
}

func (s *bitset) push(on bool) {
	if s.n&bitMask == 0 {
		s.bits = append(s.bits, 0)
	}
	if on {
		s.bits[s.n>>bitShift] |= 1 << (s.n & bitMask)
	}
	s.n++
}

// validity builds the validity bit set of a column as rows are added to it. It holds no bits until the first null, and
// then holds them all, so a column with no null has none and the frame holds nil for it.
type validity struct {
	set bitset
	// n is the number of rows added.
	n int
	// hint is the number of rows that are expected, for the capacity of the bit set.
	hint int
}

func (v *validity) push(valid bool) {
	if v.set.bits == nil {
		if valid {
			v.n++
			return
		}
		v.start()
	}
	v.set.push(valid)
	v.n++
}

// start makes the bit set at the first null, with every row added so far valid.
func (v *validity) start() {
	v.set.bits = make([]byte, 0, bitBytes(max(v.hint, v.n+1)))
	for range v.n >> bitShift {
		v.set.bits = append(v.set.bits, fullByte)
	}
	if rest := v.n & bitMask; rest > 0 {
		v.set.bits = append(v.set.bits, 1<<rest-1)
	}
	v.set.n = v.n
}

// bytes returns the bit set, which is nil when every row has a value.
func (v *validity) bytes() []byte { return v.set.bits }

// at reports whether row i has a value.
func (v *validity) at(i int) bool { return v.set.bits == nil || bitSet(v.set.bits, i) }

// column is a column of values that may have nulls. A null holds the zero value in its place.
type column[T any] struct {
	vals  []T
	valid validity
}

// size makes room for rows rows.
func (c *column[T]) size(rows int) {
	if rows > 0 {
		c.vals = make([]T, 0, rows)
	}
	c.valid.hint = rows
}

func (c *column[T]) push(x T) {
	c.vals = append(c.vals, x)
	c.valid.push(true)
}

func (c *column[T]) pushNull() {
	var zero T
	c.vals = append(c.vals, zero)
	c.valid.push(false)
}

// textColumn is the values of a string column: one blob and where each value ends.
type textColumn struct {
	blob []byte
	offs []uint32
}

// size makes room for rows rows, with the offsets of a column that has none: the one that starts the first value.
func (t *textColumn) size(rows int) {
	t.offs = make([]uint32, 1, rows+1)
}

// capped is a value of a string column that was cut to its cap, with the marker where it was cut.
type capped[S ~string | ~[]byte] struct {
	text   S
	marker bool
}

// capValue cuts a value to limit bytes, with the marker when it was longer.
func capValue[S ~string | ~[]byte](s S, limit int) capped[S] {
	if len(s) <= limit {
		return capped[S]{text: s}
	}
	return capped[S]{text: s[:cutAt(s, limit-len(ellipsis))], marker: true}
}

// width returns the bytes that the value takes.
func (c capped[S]) width() int {
	if c.marker {
		return len(c.text) + len(ellipsis)
	}
	return len(c.text)
}

// pushText adds a value to a string column.
func pushText[S ~string | ~[]byte](t *textColumn, c capped[S]) {
	t.blob = append(t.blob, c.text...)
	if c.marker {
		t.blob = append(t.blob, ellipsis...)
	}
	t.offs = append(t.offs, u32(len(t.blob)))
}

// u32 converts the length of a blob, or the number of a row, to the type that the columns hold it in.
func u32(n int) uint32 {
	return uint32(n) //nolint:gosec // A blob is at most MaxResponseBytes and rows at most MaxRows, which builders hold.
}

// code16 converts a code of a vocabulary, which is at most the 8 of the longest, to the type of an enum column.
func code16(code int) uint16 {
	return uint16(code) //nolint:gosec // A code is the position in a vocabulary of at most 8 words.
}
