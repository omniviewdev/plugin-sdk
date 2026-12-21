package plugin

import (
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

	// patchChangeWireSlack is what the wire form of one change holds beyond the sizes ValidatePatch counts:
	// the tags and lengths of the change, of its path and of each segment, of its value and of its expectation.
	patchChangeWireSlack = 128
	// maxPatchWireBytes bounds the bytes of the changes of one frame.
	maxPatchWireBytes = resourcev2.MaxPatchBytes + resourcev2.MaxPatchChanges*patchChangeWireSlack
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
	s.patchBytes += len(v)
	if s.patchBytes > maxPatchWireBytes {
		return limited("patch exceeds its byte limit")
	}
	return nil
}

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
		return invalid("an update carries an input or a patch, never both")
	}
	return nil
}
