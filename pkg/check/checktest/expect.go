package checktest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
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
		at := placeOf(&found[i])
		if places[at] != nil {
			h.failf("fixture %s: %v: two results, of which one would not be judged", w.path, at)
			return
		}
		places[at] = &found[i]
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
	if want.Reasons != nil && !slices.Equal(is.Reasons, want.Reasons) {
		add("reasons: got %q, want %q", is.Reasons, want.Reasons)
	}
	if want.Fingerprint != "" && got.fingerprint != want.Fingerprint {
		add("fingerprint: got %s, want %s", got.fingerprint, want.Fingerprint)
	}
	if want.Evidence != nil || want.NoEvidence != nil {
		evidenceHeld(want, is.Evidence, add)
	}
	return out
}

// evidenceHeld compares every item by name: one with a value under evidence, as a value, and one without under
// no_evidence, by its reason.
func evidenceHeld(want *expectation, got []check.EvidenceItem, add func(string, ...any)) {
	values, reasons := map[string]json.RawMessage{}, map[string]check.Reason{}
	for _, item := range got {
		if item.Reason != "" {
			reasons[item.Name] = item.Reason
		} else {
			values[item.Name] = item.Value
		}
	}
	for _, name := range slices.Sorted(maps.Keys(want.Evidence)) {
		is, ok := values[name]
		switch {
		case !ok && reasons[name] != "":
			add("evidence.%s: has no value (%s), want %s", name, reasons[name], want.Evidence[name])
			delete(reasons, name)
		case !ok:
			add("evidence.%s: there is none", name)
		case !sameValue(is, want.Evidence[name]):
			add("evidence.%s: got %s, want %s", name, is, want.Evidence[name])
		}
		delete(values, name)
	}
	for _, name := range slices.Sorted(maps.Keys(values)) {
		add("evidence.%s: got %s, which is not expected", name, values[name])
	}
	for _, name := range slices.Sorted(maps.Keys(want.NoEvidence)) {
		if reasons[name] != want.NoEvidence[name] {
			add("no_evidence.%s: got %q, want %s", name, reasons[name], want.NoEvidence[name])
		}
		delete(reasons, name)
	}
	for _, name := range slices.Sorted(maps.Keys(reasons)) {
		add("evidence.%s: has no value (%s), which is not expected", name, reasons[name])
	}
}

// sameValue reports whether two JSON values are one, with numbers compared as they are written: a float64 does
// not tell a large whole number from the next.
func sameValue(a, b []byte) bool {
	x, okX := decodeExact(a)
	y, okY := decodeExact(b)
	return okX && okY && equalValue(x, y)
}

func decodeExact(data []byte) (any, bool) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var out any
	return out, decoder.Decode(&out) == nil
}

func equalValue(a, b any) bool {
	switch a := a.(type) {
	case json.Number:
		other, ok := b.(json.Number)
		x, okX := new(big.Rat).SetString(a.String())
		y, okY := new(big.Rat).SetString(other.String())
		return ok && okX && okY && x.Cmp(y) == 0
	case []any:
		other, ok := b.([]any)
		return ok && slices.EqualFunc(a, other, equalValue)
	case map[string]any:
		other, ok := b.(map[string]any)
		return ok && maps.EqualFunc(a, other, equalValue)
	}
	return a == b
}
