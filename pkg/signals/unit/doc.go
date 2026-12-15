// Package unit is the one registry of the units that a signal's values are in.
//
// Values are always in the base unit: bytes, never mebibytes; seconds, never
// milliseconds; cores, never millicores. Scaling a value for display, to MiB, ms or
// m, belongs to a formatter and happens nowhere else. A provider converts what its
// source reports, such as a Kubernetes quantity, into the base unit before it
// builds a frame. The registry parses no native text.
//
// The registry holds nine units: None, which is a number with no unit; the base
// units Cores, Bytes, Seconds and Count; Ratio and Percent; and the two rates
// BytesPerSecond and CountPerSecond. A unit has an Entry: its ID, its Dimension and,
// for a rate, the unit of time it is per.
//
// A Dimension is the family a formatter scales within: 1,536 bytes and 1.5 KiB are
// one dimension. A rate is in the dimension of what it counts, so BytesPerSecond is
// in the bytes dimension and is per seconds. Ratio is a fraction from 0 to 1 and
// Percent is the same quantity from 0 to 100. They share a dimension and stay two
// units, because the same number is a different value in each, and a formatter must
// know which one it holds.
//
// The registry is made by functions that return new values and has no package
// variable, so no caller can change what another reads.
package unit
