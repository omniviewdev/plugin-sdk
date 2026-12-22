package resourcev2

import (
	"slices"
	"strings"
)

// Field patch. An update can change the places of a stored object that it names, and
// nothing else, instead of replacing the whole object: a form that edits three fields
// sends three changes, each with what the person saw, and the provider applies all of
// them or none.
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
	// MaxPatchBytes is the most bytes of one patch: the bytes of the segments of every path,
	// and of every value and expected value in its wire form, added together.
	MaxPatchBytes = 1 << 20
)

// Bounds of the field map of a conflict (ResourceOperationError.Fields). They are the transport's: a map over
// any of them is dropped whole, so ConflictFields builds one that is under all three.
const (
	MaxConflictFields      = 32
	MaxConflictKeyBytes    = 256
	MaxConflictSentenceLen = 200
)

// mutationInputOrPatch is the one sentence that says a mutation request carries an input or a patch. Every path
// that finds a request with both or with neither says it.
const mutationInputOrPatch = "a mutation request carries an input or a patch, and never both or neither"

// FieldChange is one change of a field patch. The meaning of a patch is the same for every provider, and
// resourcetest.ApplyPatch is its reference:
//
//   - A patch is a merge over maps. A path names a member of nested maps from the root of the stored object,
//     and nothing else: it never names an element of a list. A list is a value, and a change sets it whole.
//   - Setting a place sets the member, and creates any parent map that is missing.
//   - Removing a place removes the member. A place that is already absent is a success that changes nothing,
//     unless the change states an expectation that does not hold. The parent map stays, even when the removal
//     leaves it empty.
//   - A parent that exists and is not a map (a scalar or a list) is a CONFLICT that names the change's path.
//   - An expectation has three states: none (Expected is nil and ExpectAbsent is false: nothing is checked),
//     a value (Expected: the place must exist and equal it exactly, kind included), and absent (ExpectAbsent:
//     the place must not exist). A change with both Expected and ExpectAbsent is invalid. A place under a
//     missing parent is absent. Two values are equal when their kinds are the same (an int64 2 never equals a
//     double 2.0), lists hold equal members in the same order, maps hold the same keys with equal members (the
//     order of keys is no part of a map), and timestamps name the same instant (a "Z" and a "+00:00" are equal).
//   - Every change of a patch is checked against the stored object, and then all of them are applied or none
//     is. A failed expectation, and a parent that is not a map, make the whole patch a CONFLICT whose
//     ResourceOperationError.Fields names every such change's place (see ConflictFields).
//   - The changes of a patch do not overlap, so their order never decides the result.
type FieldChange struct {
	// Path is where the change is, as the plain keys of nested maps (see ValidatePatchPath). A key such
	// as "~" or "/" is a key like any other: nothing in a path is an escape or a separator. The name of
	// a member that every object inherits, such as "__proto__", is a plain key here.
	Path FieldPath `json:"path"`
	// Value is the new value. It is nil exactly when Remove is set.
	Value *Value `json:"value,omitempty"`
	// Remove removes the place. It is set exactly when Value is nil.
	Remove bool `json:"remove,omitempty"`
	// Expected is the value the person saw at Path. Nil, with ExpectAbsent unset, asks for no check of
	// the place.
	Expected *Value `json:"expected,omitempty"`
	// ExpectAbsent says the person saw nothing at Path, and the place must not exist. It is never set
	// with Expected.
	ExpectAbsent bool `json:"expectedAbsent,omitempty"`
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

// ConflictFields builds the field map of a CONFLICT that names the places of a patch that did not hold, one public
// sentence for each. The transport drops a map whole when it breaks a bound, and a patch of 256 changes can name
// more places than a map holds, so the map is the first MaxConflictFields places whose pointer fits in
// MaxConflictKeyBytes: a place that does not fit, and the places after the limit, are left out, and the CONFLICT's
// Message says that the object changed. It returns nil when the sentence is not 1 to MaxConflictSentenceLen bytes of
// plain text, or no place fits. The sentence is public: it never holds a value found or sent.
func ConflictFields(sentence string, paths ...FieldPath) map[string]string {
	if len(sentence) == 0 || len(sentence) > MaxConflictSentenceLen || !plainPresentationText(sentence) {
		return nil
	}
	var fields map[string]string
	for _, path := range paths {
		if len(fields) == MaxConflictFields {
			break
		}
		pointer := path.Pointer()
		if len(pointer) == 0 || len(pointer) > MaxConflictKeyBytes {
			continue
		}
		if fields == nil {
			fields = make(map[string]string, min(len(paths), MaxConflictFields))
		}
		fields[pointer] = sentence
	}
	return fields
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
		return invalid(mutationInputOrPatch)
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
	if err := ValidatePatchPath(change.Path); err != nil {
		return 0, err
	}
	if change.Remove == (change.Value != nil) {
		return 0, invalid("a change sets a value or removes the place, and never both or neither")
	}
	if change.Expected != nil && change.ExpectAbsent {
		return 0, invalid("a change expects a value or expects the place absent, and never both")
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

// ValidatePatchPath checks the path of a change: 1 to MaxFieldPathSegments segments of 1 to
// MaxFieldPathSegmentBytes bytes, each a plain key of text with no control or format character, and none holding a
// "*", "?", "[" or "]", made of digits alone (an index, with or without a leading zero) or equal to "-" (the end of
// a list). The names of members that every object inherits are plain keys. A path that breaks a rule is refused
// with a sentence that names no segment, so a host can move a refused change up to its parent map before it sends
// the patch. A count or a size over its bound is RESOURCE_LIMIT; any other violation is INVALID_REQUEST.
func ValidatePatchPath(path FieldPath) error {
	if len(path) == 0 {
		return invalid("patch path is empty")
	}
	if len(path) > MaxFieldPathSegments {
		return limited("patch path exceeds its limit")
	}
	for _, segment := range path {
		err := validateKeySegment(segment, false)
		if ErrorCode(err) == "RESOURCE_LIMIT" {
			return limited("patch path exceeds its limit")
		}
		if err != nil || segment == "-" {
			return invalid("patch path is not a path of plain keys")
		}
	}
	return nil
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
