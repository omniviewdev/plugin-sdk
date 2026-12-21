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
	} {
		recording := &recorder{TB: t}
		CheckPatchHandler(recording, handler)
		if recording.failures == 0 {
			t.Errorf("%s passed the conformance run", name)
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
