package resourcetest

import (
	"errors"
	"slices"
	"testing"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

func TestTheReferenceApplierAnswersEveryCase(t *testing.T) {
	CheckPatchHandler(t, ApplyPatch)
}

// recorder is a testing.TB that counts the failures a conformance run reports instead of failing the test.
type recorder struct {
	testing.TB

	failures int
}

func (r *recorder) Errorf(string, ...any) { r.failures++ }

// applyEach applies the changes of a patch one at a time and keeps those that hold: a handler that skips the rest.
func applyEach(body resourcev2.Value, patch changes) (resourcev2.Value, error) {
	var holding changes
	for i := range patch {
		if _, err := ApplyPatch(body, patch[i:i+1]); err == nil {
			holding = append(holding, patch[i])
		}
	}
	return ApplyPatch(body, holding)
}

func ignoreExpectations(body resourcev2.Value, patch changes) (resourcev2.Value, error) {
	stripped := slices.Clone(patch)
	for i := range stripped {
		stripped[i].Expected, stripped[i].ExpectAbsent = nil, false
	}
	return ApplyPatch(body, stripped)
}

func refuseAbsentRemoval(body resourcev2.Value, patch changes) (resourcev2.Value, error) {
	out, err := ApplyPatch(body, patch)
	for i := range patch {
		last := patch[i].Path[len(patch[i].Path)-1]
		if _, present := body.Map["spec"].Map[last]; patch[i].Remove && !present && err == nil {
			return resourcev2.Value{}, resourcev2.NewError("NOT_FOUND", "The place is absent.")
		}
	}
	return out, err
}

func writeIntoTheInput(body resourcev2.Value, patch changes) (resourcev2.Value, error) {
	out, err := ApplyPatch(body, patch)
	if err == nil {
		body.Map["touched"] = resourcev2.Value{Kind: "bool", Bool: true}
	}
	return out, err
}

// rebuildParent writes each set into a parent map it creates afresh when the parent is missing from the stored
// object, as a translation to JSON Patch that writes `add /parent {}` before each member does: the first member
// is lost.
func rebuildParent(body resourcev2.Value, patch changes) (resourcev2.Value, error) {
	out, err := ApplyPatch(body, patch)
	if err != nil {
		return out, err
	}
	out = clone(body)
	for i := range patch {
		change := &patch[i]
		if change.Remove {
			remove(&out, change.Path)
			continue
		}
		for end := 1; end < len(change.Path); end++ {
			if _, found, _ := lookup(body, change.Path[:end]); !found {
				remove(&out, change.Path[:end])
				break
			}
		}
		set(&out, change.Path, *change.Value)
	}
	return out, nil
}

// timestampsAsText is a handler that does not hold a timestamp expectation that names the stored instant at another
// offset: it compares timestamps as text.
func timestampsAsText(body resourcev2.Value, patch changes) (resourcev2.Value, error) {
	for i := range patch {
		if expected := patch[i].Expected; expected != nil && expected.Kind == kindTime {
			return resourcev2.Value{}, &resourcev2.ResourceOperationError{Code: "CONFLICT", Message: "The object changed."}
		}
	}
	return ApplyPatch(body, patch)
}

func nameNoPlace(body resourcev2.Value, patch changes) (resourcev2.Value, error) {
	out, err := ApplyPatch(body, patch)
	var typed *resourcev2.ResourceOperationError
	if errors.As(err, &typed) {
		return out, &resourcev2.ResourceOperationError{Code: typed.Code, Message: typed.Message}
	}
	return out, err
}

// A provider whose handler drifts from the meaning of a patch fails the run, whichever way it drifts.
func TestAHandlerThatDriftsFromTheMeaningOfAPatchFailsTheRun(t *testing.T) {
	for name, handler := range map[string]PatchHandler{
		"one that applies the changes that hold and skips the others": applyEach,
		"one that ignores what the person saw":                        ignoreExpectations,
		"one that refuses to remove a place that is absent":           refuseAbsentRemoval,
		"one that writes into the object it was given":                writeIntoTheInput,
		"one that names no place of a conflict":                       nameNoPlace,
		"one that rebuilds a missing parent for each change":          rebuildParent,
		"one that compares timestamps as text":                        timestampsAsText,
	} {
		recording := &recorder{TB: t}
		CheckPatchHandler(recording, handler)
		if recording.failures == 0 {
			t.Errorf("%s passed the conformance run", name)
		}
	}
}

// Equality is by kind, by order for a list, by key and not by key order for a map, and by instant for a timestamp.
func TestEqualityOfValuesIsExactByKindAndByInstantForTimestamps(t *testing.T) {
	timestamp := func(s string) resourcev2.Value { return resourcev2.Value{Kind: kindTime, Timestamp: s} }
	for name, tc := range map[string]struct {
		a, b resourcev2.Value
		want bool
	}{
		"an int64 and a double of one number": {num("2"), resourcev2.Value{Kind: "double", Double: 2}, false},
		"two int64 of one number":             {num("2"), num("2"), true},
		"a list in another order":             {list(num("1"), num("2")), list(num("2"), num("1")), false},
		"a list in one order":                 {list(num("1"), num("2")), list(num("1"), num("2")), true},
		"maps with the same members": {
			object(map[string]resourcev2.Value{"a": num("1"), "b": num("2")}),
			object(map[string]resourcev2.Value{"b": num("2"), "a": num("1")}), true,
		},
		"a map with another member":  {object(map[string]resourcev2.Value{"a": num("1")}), object(nil), false},
		"an empty map and a nil map": {object(map[string]resourcev2.Value{}), object(nil), true},
		"Z and +00:00":               {timestamp("2026-01-02T03:04:05Z"), timestamp("2026-01-02T03:04:05+00:00"), true},
		"one instant at two offsets": {timestamp("2026-01-02T03:04:05Z"), timestamp("2026-01-02T05:04:05+02:00"), true},
		"two instants":               {timestamp("2026-01-02T03:04:05Z"), timestamp("2026-01-02T03:04:06Z"), false},
		"a fraction of zero":         {timestamp("2026-01-02T03:04:05Z"), timestamp("2026-01-02T03:04:05.000Z"), true},
	} {
		if got := equal(tc.a, tc.b); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestAConflictNamesItsPlacesByEscapedPointer(t *testing.T) {
	_, err := ApplyPatch(stored(), changes{
		expecting(setTo(num("1"), "meta", "labels", "app.io/name~x"), num("9")),
		setTo(str("x"), "scalar", "inner"),
	})
	want := []string{"/meta/labels/app.io~1name~0x", "/scalar/inner"}
	if got := Pointers(err); !slices.Equal(got, want) {
		t.Fatalf("the conflict names %q, want %q", got, want)
	}
}

func TestAnInvalidPatchIsRefusedBeforeItIsChecked(t *testing.T) {
	both := resourcev2.FieldChange{Path: path("a"), Remove: true, Value: &resourcev2.Value{Kind: "bool"}}
	for name, patch := range map[string]changes{
		"a place and its parent": {setTo(num("1"), "spec"), setTo(num("2"), "spec", "replicas")},
		"an index":               {setTo(num("1"), "list", "0")},
		"a value and a removal":  {both},
		"the end of a list":      {setTo(num("1"), "list", "-")},
		"no changes":             {},
	} {
		if _, err := ApplyPatch(stored(), patch); resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
			t.Errorf("%s: %v", name, err)
		}
	}
	_, err := ApplyPatch(str("not a map"), changes{removeAt("a")})
	if resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
		t.Errorf("an object that is not a map: %v", err)
	}
}

// The patched object shares no map or list with the object it came from, in either direction.
func TestThePatchedObjectSharesNothingWithTheStoredOne(t *testing.T) {
	body := stored()
	out, err := ApplyPatch(body, changes{setTo(str("x"), "spec", "template", "image")})
	if err != nil {
		t.Fatal(err)
	}
	out.Map["meta"].Map["labels"].Map["app"] = str("changed")
	out.Map["list"].List[0] = num("99")
	if !equal(body, stored()) {
		t.Fatal("changing the result changed the stored object")
	}
}
