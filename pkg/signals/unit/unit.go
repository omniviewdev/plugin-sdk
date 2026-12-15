package unit

// ID names a unit of the registry. The zero value, the empty text, is no unit:
// a field with no unit says None.
type ID string

const (
	// None is a number with no unit.
	None ID = "none"
	// Cores is CPU cores.
	Cores ID = "cores"
	// Bytes is bytes.
	Bytes ID = "bytes"
	// Seconds is seconds.
	Seconds ID = "seconds"
	// Count is a count of things.
	Count ID = "count"
	// Ratio is a fraction, from 0 to 1.
	Ratio ID = "ratio"
	// Percent is a fraction from 0 to 100.
	Percent ID = "percent"
	// BytesPerSecond is bytes per second.
	BytesPerSecond ID = "bytes_per_second"
	// CountPerSecond is a count of things per second.
	CountPerSecond ID = "count_per_second"
)

// Dimension is the family of quantities that a formatter scales within.
type Dimension string

const (
	// DimensionNone is a number with no unit.
	DimensionNone Dimension = "none"
	// DimensionCount is a count of things.
	DimensionCount Dimension = "count"
	// DimensionBytes is an amount of data.
	DimensionBytes Dimension = "bytes"
	// DimensionSeconds is a length of time.
	DimensionSeconds Dimension = "seconds"
	// DimensionCores is an amount of CPU.
	DimensionCores Dimension = "cores"
	// DimensionRatio is a fraction, in Ratio from 0 to 1 and in Percent from 0 to 100.
	DimensionRatio Dimension = "ratio"
)

// Entry describes one unit.
type Entry struct {
	// ID is the unit.
	ID ID
	// Dimension is the family a formatter scales the unit within.
	Dimension Dimension
	// Per is the unit of time of a rate, Seconds for the two rates, and empty for every other unit.
	Per ID
}

// entryCount is the number of units. A table that is longer does not compile, and a
// test refuses one that is shorter.
const entryCount = 9

// table is the registry, in the order All lists it. It returns a new array, so no
// caller can change what another reads.
func table() [entryCount]Entry {
	return [entryCount]Entry{
		{ID: None, Dimension: DimensionNone},
		{ID: Cores, Dimension: DimensionCores},
		{ID: Bytes, Dimension: DimensionBytes},
		{ID: Seconds, Dimension: DimensionSeconds},
		{ID: Count, Dimension: DimensionCount},
		{ID: Ratio, Dimension: DimensionRatio},
		{ID: Percent, Dimension: DimensionRatio},
		{ID: BytesPerSecond, Dimension: DimensionBytes, Per: Seconds},
		{ID: CountPerSecond, Dimension: DimensionCount, Per: Seconds},
	}
}

// Valid reports whether id is in the registry. The empty text is not.
func Valid(id ID) bool {
	_, ok := Lookup(id)
	return ok
}

// Lookup returns the entry of id, and false for text that is not in the registry. The
// text is matched exactly: case and spacing matter.
func Lookup(id ID) (Entry, bool) {
	for _, entry := range table() {
		if entry.ID == id {
			return entry, true
		}
	}
	return Entry{}, false
}

// All returns the nine entries in a stable order, the order the units are declared
// in, with None first. Every call returns a new slice, which the caller may change.
func All() []Entry {
	entries := table()
	return entries[:]
}

// Dimensions returns every dimension that an entry has, in a stable order. Every
// call returns a new slice, which the caller may change.
func Dimensions() []Dimension {
	return []Dimension{
		DimensionNone, DimensionCount, DimensionBytes, DimensionSeconds, DimensionCores, DimensionRatio,
	}
}
