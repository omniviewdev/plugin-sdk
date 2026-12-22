package checktest

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/check/eval"
	"github.com/omniviewdev/plugin-sdk/pkg/severity"
)

func firing(s *judged, part string) result {
	return result{
		subject: s.given.ID, at: s, check: nil, fingerprint: s.given.ID + part,
		found: eval.Evaluation{
			Check: "demo/c", Part: nil,
			Result: check.Result{
				Outcome: check.OutcomeFire, Reason: "", Detail: "", Message: "", Evidence: nil, Cost: 0,
			},
		},
	}
}

// boundTo is a compiled check with one related binding.
func boundTo(t *testing.T, name string) *eval.Check {
	t.Helper()
	lib, issues := eval.Compile("demo", check.Pack{Schema: check.PackSchema, Checks: []check.Check{{
		ID: "demo/c", Version: "1.0.0", Title: "c", Category: check.CategoryReliability,
		Severity: severity.Warning, Maturity: check.MaturityStable,
		Target: check.Target{Provider: "demo", Type: "widget"}, When: "true",
		Bind: map[string]check.Binding{name: {Related: &check.Related{
			Follow: []check.Hop{{Rel: "owns", Dir: check.DirectionIn}},
		}}},
	}}})
	compiled, ok := lib.Check("demo/c")
	if !ok {
		t.Fatal(issues)
	}
	return compiled
}

// The related keys of a subject are made once, and nothing is made for more findings than links are read of.
func TestTheFindingsOfAFixtureAreBoundedAndShareTheirRelatedKeys(t *testing.T) {
	given := &subject{ID: "a", Bindings: map[string]binding{"o": {Related: []relatedNode{{Subject: "a"}}}}}
	w := &world{subjects: []judged{{given: given, key: "k"}}, byID: map[string]int{"a": 0}}
	found := []result{firing(&w.subjects[0], "1"), firing(&w.subjects[0], "2")}
	bound := boundTo(t, "o")
	found[0].check, found[1].check = bound, bound
	findings, err := w.findings(found)
	if err != nil || len(findings) != 2 ||
		reflect.ValueOf(findings[0].Related).Pointer() != reflect.ValueOf(findings[1].Related).Pointer() {
		t.Errorf("%v, %v", findings, err)
	}
	for range eval.MaxLinkFindings {
		found = append(found, found[0])
	}
	if findings, err = w.findings(found); findings != nil || !errors.Is(err, eval.ErrTooManyLinks) {
		t.Errorf("%d findings, %v", len(findings), err)
	}
}

// Two results at one place would leave one of them unjudged.
func TestTwoResultsAtOnePlaceFail(t *testing.T) {
	given := &subject{ID: "a"}
	w := &world{fixture: &fixture{}, subjects: []judged{{given: given}}, byID: map[string]int{"a": 0}}
	h := &harness{lib: &eval.Library{}}
	h.compare(w, named{}, []result{firing(&w.subjects[0], ""), firing(&w.subjects[0], "")})
	if len(h.failures) != 1 || !strings.Contains(h.failures[0], "two results") {
		t.Errorf("%q", h.failures)
	}
}
