package signals

import "math"

// A frame has two wire forms. Between a plugin and the host it is a protobuf message (ToProto and FromProto, and the
// messages of proto/v1/signals), which is binary and compact, and from the host to a window it is columnar JSON
// (Frame.AppendJSON and FromJSON). Both carry the same things in the same shape, and both decoders check what they read
// against the caps of limits.go before they allocate, and leave to Validate every rule of the contract.

// refuseWire makes an Error for a message or a document that is not the wire form of a frame. The detail is a
// sentence of this package, and never holds text that came from the wire.
func refuseWire(field string, row int, detail string) *Error {
	return refuse(RuleWire, field, row, detail)
}

// roleAt returns the role of field i in the schema, and the empty text where the schema has no such field, which is the
// case for every field of a frame whose kind is not one that this package knows.
func (s *schema) roleAt(i int) string {
	if i < s.n {
		return s.fields[i].role
	}
	return ""
}

// u32ToInt returns a count of the wire as an int, and the largest count that every int holds for one that is above
// it, so that a count that is far too large is above every cap.
func u32ToInt(x uint32) int { return int(min(x, math.MaxInt32)) }
