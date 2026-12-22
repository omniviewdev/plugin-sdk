package checktest

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
)

// place is where a result is: a subject, a check and a part.
type place struct{ subject, check, part string }

func (p place) String() string {
	out := "subject " + p.subject + ", check " + p.check
	if p.part != "" {
		out += ", part " + p.part
	}
	return out
}

func placeOf(r *result) place { return place{subject: r.subject, check: r.found.Check, part: r.part()} }

// compare holds the results of a fixture against what it expects. Every result of a check that names the fixture
// is expected, and every outcome that the check claims for the fixture is among them.
func (h *harness) compare(w *world, claims named, found []result) {
	places := make(map[place]*result, len(found))
	for i := range found {
		places[placeOf(&found[i])] = &found[i]
	}
	links, err := h.links(w, found)
	if err != nil {
		h.failf("fixture %s: links: %v", w.path, err)
	}
	expected := map[place]bool{}
	for i := range w.fixture.Expect {
		want := &w.fixture.Expect[i]
		at := place{subject: want.Subject, check: want.Check, part: want.Part}
		got := places[at]
		switch {
		case expected[at]:
			h.failf("fixture %s: expect[%d]: %v is expected twice", w.path, i, at)
		case got == nil:
			h.failf("fixture %s: %v: expected %s, and there is no result", w.path, at, want.Outcome)
		default:
			for _, problem := range held(want, got) {
				h.failf("fixture %s: %v: %s", w.path, at, problem)
			}
			if want.Links != nil {
				h.linksHeld(w, at, *want.Links, got, links, found)
			}
		}
		expected[at] = true
	}
	for i := range found {
		if at := placeOf(&found[i]); claims[at.check] != nil && !expected[at] {
			h.failf("fixture %s: %v: %s, which is not expected", w.path, at, found[i].found.Result.Outcome)
		}
	}
	h.proved(w, claims, found, expected)
}

// proved says which outcome that a check names the fixture for has no result that is expected.
func (h *harness) proved(w *world, claims named, found []result, expected map[place]bool) {
	for _, id := range slices.Sorted(maps.Keys(claims)) {
		for _, outcome := range claims[id] {
			proved := slices.ContainsFunc(found, func(r result) bool {
				return r.found.Check == id && r.found.Result.Outcome == outcome && expected[placeOf(&r)]
			})
			if !proved {
				h.failf("fixture %s: check %s names it for %s, and it expects no such result", w.path, id, outcome)
			}
		}
	}
}

// held says where a result is not what is expected of it.
func held(want *expectation, got *result) []string {
	var out []string
	add := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	is := got.found.Result
	if is.Outcome != want.Outcome {
		add("got %s (%s %s), want %s", is.Outcome, is.Reason, is.Detail, want.Outcome)
		return out
	}
	if want.Reason != "" && is.Reason != want.Reason {
		add("reason: got %s, want %s", is.Reason, want.Reason)
	}
	if want.Message != nil && is.Message != *want.Message {
		add("message: got %q, want %q", is.Message, *want.Message)
	}
	if want.Fingerprint != "" && got.fingerprint != want.Fingerprint {
		add("fingerprint: got %s, want %s", got.fingerprint, want.Fingerprint)
	}
	if want.Evidence != nil {
		evidenceHeld(want.Evidence, is.Evidence, add)
	}
	return out
}

// evidenceHeld compares the evidence by name, as values: an item with no value is its reason.
func evidenceHeld(want map[string]json.RawMessage, got []check.EvidenceItem, add func(string, ...any)) {
	values := make(map[string]string, len(got))
	for _, item := range got {
		values[item.Name] = string(item.Value)
		if item.Reason != "" {
			values[item.Name] = "no value: " + string(item.Reason)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		is, ok := values[name]
		if !ok {
			add("evidence.%s: there is none", name)
		} else if !sameValue([]byte(is), want[name]) {
			add("evidence.%s: got %s, want %s", name, is, want[name])
		}
		delete(values, name)
	}
	for _, name := range slices.Sorted(maps.Keys(values)) {
		add("evidence.%s: got %s, which is not expected", name, values[name])
	}
}

func sameValue(a, b []byte) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}
