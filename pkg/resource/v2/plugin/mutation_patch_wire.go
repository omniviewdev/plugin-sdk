package plugin

import (
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/reflect/protoreflect"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// The bounds of a field patch (resourcev2.MaxPatchChanges, MaxPatchBytes and MaxFieldPathSegments) are held on
// the raw bytes, before the generated decoder builds a list, a path or a value of it: a count over its limit and
// a patch over its bytes are refused as the frame is walked. The path of a change is a FieldPath, which already
// holds its segment count and the bytes of a segment (presentation_wire.go). ValidateMutationRequest holds the
// same bounds again on the decoded value.

const (
	mutationInputName  = "omniview.resource.v2.MutationInput"
	mutationInputField = "input"
	mutationPatchField = "patch"
	// mutationPatchNumber is the number of the patch field, which the walk checks before it compares names.
	mutationPatchNumber = 7

	// The fields of a change that carry bytes the patch counts: the path, the value and the expectation.
	changePathField     protowire.Number = 1
	changeValueField    protowire.Number = 2
	changeExpectedField protowire.Number = 4
	pathSegmentsField   protowire.Number = 1
)

// isPatchField reports whether f is the repeated patch field of a mutation request.
func isPatchField(f protoreflect.FieldDescriptor) bool {
	return f.Number() == mutationPatchNumber && f.Name() == mutationPatchField &&
		f.ContainingMessage().FullName() == mutationInputName
}

// countPatch counts one change of a patch before the list can be allocated.
func (s *wireMessage) countPatch(f protoreflect.FieldDescriptor) error {
	if !isPatchField(f) {
		return nil
	}
	s.patchChanges++
	if s.patchChanges > resourcev2.MaxPatchChanges {
		return limited("patch has too many changes")
	}
	return nil
}

// admitPatchBytes adds one change to the bytes of the patch before the change is walked.
func (s *wireMessage) admitPatchBytes(f protoreflect.FieldDescriptor, v []byte) error {
	if !isPatchField(f) {
		return nil
	}
	s.patchBytes += patchChangeBytes(v)
	if s.patchBytes > resourcev2.MaxPatchBytes {
		return limited("patch exceeds its byte limit")
	}
	return nil
}

// patchChangeBytes counts what one change adds to the bytes of a patch: the bytes of the segments of its path and
// the encoded bytes of its value and of its expected value, which is what ValidateMutationRequest counts. A change
// that does not parse counts what was read before it broke: the walk of the frame refuses it next.
func patchChangeBytes(change []byte) int {
	size := 0
	for len(change) > 0 {
		number, wire, n := protowire.ConsumeTag(change)
		if n < 0 {
			return size
		}
		change = change[n:]
		if wire != protowire.BytesType {
			if n = protowire.ConsumeFieldValue(number, wire, change); n < 0 {
				return size
			}
			change = change[n:]
			continue
		}
		field, n := protowire.ConsumeBytes(change)
		if n < 0 {
			return size
		}
		change = change[n:]
		if number == changePathField {
			size += pathSegmentBytes(field)
			continue
		}
		if number == changeValueField || number == changeExpectedField {
			size += len(field)
		}
	}
	return size
}

// pathSegmentBytes counts the bytes of the segments of an encoded FieldPath.
func pathSegmentBytes(path []byte) int {
	size := 0
	for len(path) > 0 {
		number, wire, n := protowire.ConsumeTag(path)
		if n < 0 {
			return size
		}
		path = path[n:]
		if n = protowire.ConsumeFieldValue(number, wire, path); n < 0 {
			return size
		}
		if number == pathSegmentsField && wire == protowire.BytesType {
			segment, _ := protowire.ConsumeBytes(path)
			size += len(segment)
		}
		path = path[n:]
	}
	return size
}

// mutationInputOrPatchSentence is the sentence of resourcev2 for a request with an input and a patch (a test holds
// the two equal): every path that finds one says the same.
const mutationInputOrPatchSentence = "a mutation request carries an input or a patch, and never both or neither"

// finishMutationInput refuses a request that carries an input and a patch: an update has one of the two.
func (s *wireMessage) finishMutationInput() error {
	if s.descriptor.FullName() != mutationInputName {
		return nil
	}
	fields := s.descriptor.Fields()
	input, patch := fields.ByName(mutationInputField), fields.ByName(mutationPatchField)
	if input == nil || patch == nil {
		// A schema that predates the patch has no patch field to meet an input.
		return nil
	}
	if s.seen&(uint64(1)<<input.Index()) != 0 && s.seen&(uint64(1)<<patch.Index()) != 0 {
		return invalid(mutationInputOrPatchSentence)
	}
	return nil
}
