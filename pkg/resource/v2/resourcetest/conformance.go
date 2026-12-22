package resourcetest

import (
	"errors"
	"maps"
	"slices"
	"testing"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// PatchHandler is the shape of a provider's patch function over the body of a stored object: the patched body, or a
// CONFLICT that names the places that did not hold in its Fields. It must leave body as it found it.
type PatchHandler func(body resourcev2.Value, patch []resourcev2.FieldChange) (resourcev2.Value, error)

// patchCase is one patch applied to the stored object of the fixture. Exactly one of want and conflicts is set.
type patchCase struct {
	name      string
	patch     []resourcev2.FieldChange
	want      *resourcev2.Value
	conflicts []resourcev2.FieldPath
}

type changes = []resourcev2.FieldChange

const (
	imageKey       = "image"
	storedReplicas = 2
)

func str(s string) resourcev2.Value { return resourcev2.Value{Kind: "string", String: s} }

func num(n string) resourcev2.Value { return resourcev2.Value{Kind: "int64", Int: n} }

func object(members map[string]resourcev2.Value) resourcev2.Value {
	return resourcev2.Value{Kind: kindMap, Map: members}
}

func list(members ...resourcev2.Value) resourcev2.Value {
	return resourcev2.Value{Kind: kindList, List: members}
}

// stored is the object every case starts from.
func stored() resourcev2.Value {
	labels := object(map[string]resourcev2.Value{"app": str("web")})
	return object(map[string]resourcev2.Value{
		"spec": object(map[string]resourcev2.Value{
			"replicas": num("2"),
			"paused":   {Kind: "bool"},
			"nothing":  {Kind: "null"},
			"created":  {Kind: kindTime, Timestamp: "2026-01-02T03:04:05Z"},
			"template": object(map[string]resourcev2.Value{imageKey: str("web:1")}),
		}),
		"meta":   object(map[string]resourcev2.Value{"labels": labels}),
		"list":   list(num("1"), num("2")),
		"scalar": str("text"),
	})
}

// with returns stored() with edit applied to its members.
func with(edit func(root map[string]resourcev2.Value)) *resourcev2.Value {
	body := stored()
	edit(body.Map)
	return &body
}

func spec(root map[string]resourcev2.Value) map[string]resourcev2.Value { return root["spec"].Map }

func path(keys ...string) resourcev2.FieldPath { return keys }

func setTo(value resourcev2.Value, keys ...string) resourcev2.FieldChange {
	return resourcev2.FieldChange{Path: keys, Value: &value}
}

func removeAt(keys ...string) resourcev2.FieldChange {
	return resourcev2.FieldChange{Path: keys, Remove: true}
}

func expecting(change resourcev2.FieldChange, value resourcev2.Value) resourcev2.FieldChange {
	change.Expected = &value
	return change
}

func expectingAbsent(change resourcev2.FieldChange) resourcev2.FieldChange {
	change.ExpectAbsent = true
	return change
}

func unchanged(map[string]resourcev2.Value) {}

func patchCases() []patchCase {
	var cases []patchCase
	for _, group := range [][]patchCase{setCases(), expectationCases(), removeCases(), conflictCases()} {
		cases = append(cases, group...)
	}
	return cases
}

func setCases() []patchCase {
	return []patchCase{
		{
			name:  "a set replaces the value of an existing place",
			patch: changes{setTo(num("3"), "spec", "replicas")},
			want:  with(func(root map[string]resourcev2.Value) { spec(root)["replicas"] = num("3") }),
		},
		{
			name: "two sets under one missing parent share the one map it is created as",
			patch: changes{
				expectingAbsent(setTo(str("1"), "meta", "annotations", "a")),
				expectingAbsent(setTo(str("2"), "meta", "annotations", "b")),
			},
			want: with(func(root map[string]resourcev2.Value) {
				root["meta"].Map["annotations"] = object(map[string]resourcev2.Value{"a": str("1"), "b": str("2")})
			}),
		},
		{
			name:  "a set creates the parent maps it lacks",
			patch: changes{setTo(str("x"), "new", "a", "b")},
			want: with(func(root map[string]resourcev2.Value) {
				inner := object(map[string]resourcev2.Value{"b": str("x")})
				root["new"] = object(map[string]resourcev2.Value{"a": inner})
			}),
		},
		{
			name:  "a set replaces a map whole",
			patch: changes{setTo(object(map[string]resourcev2.Value{imageKey: str("web:2")}), "spec", "template")},
			want: with(func(root map[string]resourcev2.Value) {
				spec(root)["template"] = object(map[string]resourcev2.Value{imageKey: str("web:2")})
			}),
		},
		{
			name:  "a list is a value that a set replaces whole",
			patch: changes{setTo(list(num("3")), "list")},
			want:  with(func(root map[string]resourcev2.Value) { root["list"] = list(num("3")) }),
		},
		{
			name:  "the name of an inherited member is a plain key",
			patch: changes{setTo(num("1"), "__proto__", "polluted"), setTo(num("2"), "spec", "constructor")},
			want: with(func(root map[string]resourcev2.Value) {
				root["__proto__"] = object(map[string]resourcev2.Value{"polluted": num("1")})
				spec(root)["constructor"] = num("2")
			}),
		},
	}
}

func expectationCases() []patchCase {
	return []patchCase{
		{
			name:  "a set whose expected value holds",
			patch: changes{expecting(setTo(num("3"), "spec", "replicas"), num("2"))},
			want:  with(func(root map[string]resourcev2.Value) { spec(root)["replicas"] = num("3") }),
		},
		{
			name:  "an expected null holds for a member that is null",
			patch: changes{expecting(setTo(num("1"), "spec", "nothing"), resourcev2.Value{Kind: "null"})},
			want:  with(func(root map[string]resourcev2.Value) { spec(root)["nothing"] = num("1") }),
		},
		{
			name:  "an expected absence holds for a place that is absent",
			patch: changes{expectingAbsent(setTo(str("x"), "spec", "fresh"))},
			want:  with(func(root map[string]resourcev2.Value) { spec(root)["fresh"] = str("x") }),
		},
		{
			name:  "an expected absence holds under a parent that is absent",
			patch: changes{expectingAbsent(setTo(str("x"), "none", "x"))},
			want: with(func(root map[string]resourcev2.Value) {
				root["none"] = object(map[string]resourcev2.Value{"x": str("x")})
			}),
		},
		{
			name: "a timestamp holds when it names the same instant at another offset",
			patch: changes{expecting(
				setTo(num("1"), "spec", "created"),
				resourcev2.Value{Kind: kindTime, Timestamp: "2026-01-02T04:04:05+01:00"},
			)},
			want: with(func(root map[string]resourcev2.Value) { spec(root)["created"] = num("1") }),
		},
		{
			name:  "a remove whose expected value holds",
			patch: changes{expecting(removeAt("spec", "replicas"), num("2"))},
			want:  with(func(root map[string]resourcev2.Value) { delete(spec(root), "replicas") }),
		},
	}
}

func removeCases() []patchCase {
	return []patchCase{
		{
			name:  "a remove removes the member",
			patch: changes{removeAt("spec", "paused")},
			want:  with(func(root map[string]resourcev2.Value) { delete(spec(root), "paused") }),
		},
		{
			name:  "a remove of the last member leaves its parent map, empty",
			patch: changes{removeAt("meta", "labels", "app")},
			want: with(func(root map[string]resourcev2.Value) {
				root["meta"].Map["labels"] = object(map[string]resourcev2.Value{})
			}),
		},
		{
			name:  "a remove of a place that is absent succeeds and changes nothing",
			patch: changes{removeAt("spec", "missing")},
			want:  with(unchanged),
		},
		{
			name:  "a remove under a parent that is absent succeeds and changes nothing",
			patch: changes{removeAt("none", "a", "b")},
			want:  with(unchanged),
		},
		{
			name:  "a remove that expects absence succeeds on an absent place",
			patch: changes{expectingAbsent(removeAt("spec", "missing"))},
			want:  with(unchanged),
		},
	}
}

func conflictCases() []patchCase {
	replicas := path("spec", "replicas")
	return []patchCase{
		{
			name:      "an expected value that does not hold is a conflict at the place",
			patch:     changes{expecting(setTo(num("3"), "spec", "replicas"), num("5"))},
			conflicts: []resourcev2.FieldPath{replicas},
		},
		{
			name: "an expected value of another kind does not hold",
			patch: changes{
				expecting(setTo(num("3"), "spec", "replicas"), resourcev2.Value{Kind: "double", Double: storedReplicas}),
			},
			conflicts: []resourcev2.FieldPath{replicas},
		},
		{
			name:      "an expected value of a place that is absent is a conflict",
			patch:     changes{expecting(setTo(num("3"), "spec", "missing"), num("2"))},
			conflicts: []resourcev2.FieldPath{path("spec", "missing")},
		},
		{
			name:      "an expected value under a parent that is absent is a conflict",
			patch:     changes{expecting(setTo(num("3"), "none", "x"), num("2"))},
			conflicts: []resourcev2.FieldPath{path("none", "x")},
		},
		{
			name: "a timestamp of another instant does not hold",
			patch: changes{expecting(
				setTo(num("1"), "spec", "created"),
				resourcev2.Value{Kind: kindTime, Timestamp: "2026-01-02T03:04:05+01:00"},
			)},
			conflicts: []resourcev2.FieldPath{path("spec", "created")},
		},
		{
			name:      "an expected absence of a place that exists is a conflict",
			patch:     changes{expectingAbsent(setTo(num("3"), "spec", "replicas"))},
			conflicts: []resourcev2.FieldPath{replicas},
		},
		{
			name:      "an expected absence of a member that is null is a conflict",
			patch:     changes{expectingAbsent(setTo(num("1"), "spec", "nothing"))},
			conflicts: []resourcev2.FieldPath{path("spec", "nothing")},
		},
		{
			name:      "a remove whose expected value does not hold is a conflict",
			patch:     changes{expecting(removeAt("spec", "replicas"), num("9"))},
			conflicts: []resourcev2.FieldPath{replicas},
		},
		{
			name:      "a remove of an absent place that expects a value is a conflict",
			patch:     changes{expecting(removeAt("spec", "missing"), num("2"))},
			conflicts: []resourcev2.FieldPath{path("spec", "missing")},
		},
		{
			name:      "a set under a parent that is a scalar is a conflict at the change's path",
			patch:     changes{setTo(str("x"), "scalar", "inner")},
			conflicts: []resourcev2.FieldPath{path("scalar", "inner")},
		},
		{
			name:      "a remove under a parent that is a scalar is a conflict",
			patch:     changes{removeAt("scalar", "inner")},
			conflicts: []resourcev2.FieldPath{path("scalar", "inner")},
		},
		{
			name:      "a set under a parent that is a list is a conflict: a path never names an element",
			patch:     changes{setTo(str("x"), "list", "0x")},
			conflicts: []resourcev2.FieldPath{path("list", "0x")},
		},
		{
			name:      "a scalar parent above missing ones is still a conflict",
			patch:     changes{setTo(str("x"), "scalar", "a", "b")},
			conflicts: []resourcev2.FieldPath{path("scalar", "a", "b")},
		},
		{
			name: "one change that does not hold keeps every other change from applying",
			patch: changes{
				setTo(num("3"), "spec", "replicas"),
				expecting(setTo(str("x"), "spec", "paused"), num("7")),
				setTo(str("y"), "created"),
			},
			conflicts: []resourcev2.FieldPath{path("spec", "paused")},
		},
		{
			name: "every change that does not hold is named",
			patch: changes{
				expecting(setTo(num("3"), "spec", "replicas"), num("9")),
				setTo(str("x"), "scalar", "inner"),
				setTo(str("ok"), "meta", "ok"),
			},
			conflicts: []resourcev2.FieldPath{replicas, path("scalar", "inner")},
		},
		{
			name: "a conflict names a key with a tilde and a slash by its pointer",
			patch: changes{
				expecting(setTo(num("1"), "meta", "labels", "app.io/name~x"), num("9")),
			},
			conflicts: []resourcev2.FieldPath{path("meta", "labels", "app.io/name~x")},
		},
	}
}

// CheckPatchHandler runs handler against the cases that fix the meaning of a field patch, and reports each case it
// answers differently from the reference through t. A case is the patch applied to one stored object: the body it
// must give, or the CONFLICT whose Fields must name exactly the places given, with the body left as it was.
func CheckPatchHandler(t testing.TB, handler PatchHandler) {
	t.Helper()
	for _, tc := range patchCases() {
		body := stored()
		got, err := handler(body, tc.patch)
		if !equal(body, stored()) {
			t.Errorf("%s: the handler changed the object it was given", tc.name)
		}
		if tc.want != nil {
			if err != nil {
				t.Errorf("%s: refused with %v", tc.name, err)
			} else if !equal(got, *tc.want) {
				t.Errorf("%s: the patched object is not the one the meaning of a patch gives", tc.name)
			}
			continue
		}
		checkConflict(t, tc, err)
	}
}

// checkConflict holds err to the CONFLICT that tc names, and its Fields to the pointers of its places.
func checkConflict(t testing.TB, tc patchCase, err error) {
	t.Helper()
	var typed *resourcev2.ResourceOperationError
	if !errors.As(err, &typed) || typed.Code != "CONFLICT" {
		t.Errorf("%s: answered %v, want CONFLICT", tc.name, err)
		return
	}
	var want []string
	for _, place := range tc.conflicts {
		want = append(want, place.Pointer())
	}
	slices.Sort(want)
	if got := Pointers(err); !slices.Equal(want, got) {
		t.Errorf("%s: CONFLICT names %d places, want the %d of the case", tc.name, len(got), len(want))
	}
}

// Pointers returns the places that a CONFLICT names, as the sorted pointers of its Fields, for a provider's own
// tests. It is nil for an error that is not a classified one.
func Pointers(err error) []string {
	var typed *resourcev2.ResourceOperationError
	if !errors.As(err, &typed) {
		return nil
	}
	return slices.Sorted(maps.Keys(typed.Fields))
}
