package resourcev2

import (
	"slices"
	"strings"
)

// Field patch. An update can change the places of a stored object that it names, and
// nothing else, instead of replacing the whole object: a form that edits three fields
// sends three changes, each with the value the person saw, and the provider applies
// all of them or none.
//
// A patch is data the SDK bounds before it allocates: at most MaxPatchChanges changes,
// a path of at most MaxFieldPathSegments plain keys, and at most MaxPatchBytes of paths
// and values together. It travels only to a plugin that states FeatureMutationPatch and
// only for a capability that declares Capability.Patch, and it is delivered to
// PatchMutator.MutatePatch and to nothing else (with DryRun, to MutateDryRun).

// Bounds of a field patch.
const (
	// MaxPatchChanges is the most changes of one patch.
	MaxPatchChanges = 256
	// MaxPatchBytes is the most bytes of one patch: the paths, and the values and expected
	// values in their wire form, added together.
	MaxPatchBytes = 1 << 20
)

// FieldChange is one change of a field patch: it sets the place at Path to Value, or
// removes it. The path is a FieldPath, so it is made of plain keys from the root of the
// stored object and never names an element of a list: to change a list, set the list.
type FieldChange struct {
	// Path is where the change is. A key that is "~" or "/" is a key like any other:
	// nothing in a path is an escape or a separator.
	Path FieldPath `json:"path"`
	// Value is the new value. It is nil exactly when Remove is set.
	Value *Value `json:"value,omitempty"`
	// Remove removes the place. It is set exactly when Value is nil.
	Remove bool `json:"remove,omitempty"`
	// Expected is the value the person saw at Path, and nil asks for no check of that
	// place. The provider refuses the whole patch with CONFLICT when any place holds
	// another value, and names each such place in ResourceOperationError.Fields.
	Expected *Value `json:"expected,omitempty"`
}

// Pointer returns the path as a JSON Pointer (RFC 6901), the key of a place in
// ResourceOperationError.Fields. A "~" in a key is written "~0" and a "/" is written
// "~1", so the pointer names exactly one path: the keys "a/b" and "a", "b" differ. An
// empty path is the empty pointer, which names the whole object.
func (p FieldPath) Pointer() string {
	size := 0
	for _, segment := range p {
		size += 1 + len(segment)
	}
	var b strings.Builder
	b.Grow(size)
	for _, segment := range p {
		b.WriteByte('/')
		for i := range len(segment) {
			switch segment[i] {
			case '~':
				b.WriteString("~0")
			case '/':
				b.WriteString("~1")
			default:
				b.WriteByte(segment[i])
			}
		}
	}
	return b.String()
}

// zeroValue reports whether v is the zero Value: no kind and no payload.
func zeroValue(v Value) bool {
	return v.Kind == "" && !v.Bool && v.String == "" && v.Int == "" && v.Uint == "" && v.Double == 0 &&
		v.Timestamp == "" && v.List == nil && v.Map == nil
}

// checkPatchCount refuses a patch of too many changes. It runs before anything walks the
// patch.
func checkPatchCount(changes int) error {
	if changes > MaxPatchChanges {
		return limited("patch has too many changes")
	}
	return nil
}

// validatePatch checks a request that carries a Patch: an update, with no Input, whose
// changes are bounded, each a plain path with a value or a removal, and none of which
// overlaps another. Its errors name no path and no value.
func validatePatch(v MutationRequest) error {
	if len(v.Patch) == 0 {
		return invalid("a patch has no changes")
	}
	if err := checkPatchCount(len(v.Patch)); err != nil {
		return err
	}
	if mutationOperation(v.Operation) != OperationMutationUpdate {
		return invalid("only an update takes a patch")
	}
	if !zeroValue(v.Input) {
		return invalid("an update carries an input or a patch, never both")
	}
	size := 0
	for i := range v.Patch {
		change := &v.Patch[i]
		changeSize, err := validateFieldChange(change)
		if err != nil {
			return err
		}
		size += changeSize
		if size > MaxPatchBytes {
			return limited("patch exceeds its byte limit")
		}
	}
	return validatePatchPaths(v.Patch)
}

// validateFieldChange checks one change alone and returns its size in bytes.
func validateFieldChange(change *FieldChange) (int, error) {
	if err := validatePatchPath(change.Path); err != nil {
		return 0, err
	}
	if change.Remove == (change.Value != nil) {
		return 0, invalid("a change sets a value or removes the place, and never both or neither")
	}
	size := 0
	for _, segment := range change.Path {
		size += len(segment)
	}
	for _, value := range [...]*Value{change.Value, change.Expected} {
		if value == nil {
			continue
		}
		if err := ValidateValue(*value); err != nil {
			return 0, err
		}
		size += valueWireSize(*value)
	}
	return size, nil
}

// validatePatchPath checks a path with the rules of FieldPath and says nothing of the
// segment that broke one.
func validatePatchPath(path FieldPath) error {
	err := validateFieldPath(path)
	switch ErrorCode(err) {
	case "":
		return nil
	case "RESOURCE_LIMIT":
		return limited("patch path exceeds its limit")
	default:
		return invalid("patch path is not a path of plain keys")
	}
}

// validatePatchPaths refuses two changes of one place and two changes of which one is
// inside the other: the order of the changes would then decide the result.
func validatePatchPaths(patch []FieldChange) error {
	for i := range patch {
		for j := range i {
			if pathsOverlap(patch[i].Path, patch[j].Path) {
				return invalid("patch changes overlap")
			}
		}
	}
	return nil
}

// pathsOverlap reports whether one path is the other or begins with it.
func pathsOverlap(a, b FieldPath) bool {
	n := min(len(a), len(b))
	return slices.Equal(a[:n], b[:n])
}
