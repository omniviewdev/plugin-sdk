package signals_test

import (
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// with returns a builder of a frame that makes the base frame and then changes it.
func with(base func(testing.TB) signals.Frame, change func(*signals.Frame)) func(testing.TB) signals.Frame {
	return func(t testing.TB) signals.Frame {
		t.Helper()
		f := base(t)
		change(&f)
		return f
	}
}

// setStrings makes the values the whole of a string field.
func setStrings(f *signals.Field, values ...string) {
	f.Blob, f.Offsets = nil, []uint32{0}
	for _, value := range values {
		f.Blob = append(f.Blob, value...)
		f.Offsets = append(f.Offsets, uint32(len(f.Blob)))
	}
}

// stringsOfField returns the values of a string field.
func stringsOfField(f *signals.Field, rows int) []string {
	out := make([]string, rows)
	for i := range out {
		out[i] = string(f.Bytes(i))
	}
	return out
}

// padRows returns the frame with its columns grown to rows rows, by repeating the last row of each, so that a frame
// that is over a cap on rows has columns as long as its rows. It reads what the builder would not make, and the rows
// that it adds are not valid for a kind that forbids a repeat.
func padRows(f signals.Frame, rows int) signals.Frame {
	extra := rows - f.Rows
	fields := make([]signals.Field, len(f.Fields))
	for i, field := range f.Fields {
		field.Times = pad(field.Times, extra)
		field.Numbers = pad(field.Numbers, extra)
		field.Ints = pad(field.Ints, extra)
		field.Codes = pad(field.Codes, extra)
		field.Refs = pad(field.Refs, extra)
		field.Bits = padBits(field.Bits, f.Rows, rows, false)
		field.Valid = padBits(field.Valid, f.Rows, rows, true)
		if field.Type == signals.TypeString {
			last := field.Bytes(f.Rows - 1)
			for range extra {
				field.Blob = append(field.Blob, last...)
				field.Offsets = append(field.Offsets, uint32(len(field.Blob)))
			}
		}
		fields[i] = field
	}
	f.Fields, f.Rows = fields, rows
	return f
}

// pad returns the values with the last repeated extra times, and a column that is empty as it was.
func pad[T any](values []T, extra int) []T {
	if len(values) == 0 {
		return values
	}
	out := append([]T(nil), values...)
	for range extra {
		out = append(out, values[len(values)-1])
	}
	return out
}

// padBits returns a bit set of from bits grown to to bits, where each added bit is the value given. A nil bit set is
// nil, which is every bit valid, and a bit set of bools is a column that is all zero.
func padBits(bits []byte, from, to int, on bool) []byte {
	if bits == nil {
		return nil
	}
	out := make([]byte, (to+7)/8)
	copy(out, bits)
	for i := from; i < to; i++ {
		if on {
			out[i/8] |= 1 << (i % 8)
		}
	}
	return out
}
