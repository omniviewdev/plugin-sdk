package logsv2

import (
	"testing"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

func webSource() LogSource {
	return LogSource{
		ID:     "default/web-7d9/nginx",
		Kind:   "container",
		Label:  "web-7d9 · nginx",
		Labels: map[string]string{"pod": "web-7d9", "container": "Nginx", "node": "node-A"},
	}
}

func TestMatchTextIsACaseInsensitiveSubstringOfLabelIDAndDimensionValues(t *testing.T) {
	src := webSource()
	text := searchText(&src)
	for _, needle := range []string{
		"NGINX",       // label and a dimension value, folded
		"default/web", // id
		"node-a",      // a dimension value, folded
		"WEB-7D9",     // label and value
		"7d9 · ng",    // across a label's own words
		"",            // nothing to look for keeps every source
	} {
		if !matchText(text, foldNeedle(needle)) {
			t.Errorf("needle %q did not match", needle)
		}
	}
	for _, needle := range []string{
		"pod",    // a dimension key is not searched
		"redis",  // absent
		"node-b", // absent
	} {
		if matchText(text, foldNeedle(needle)) {
			t.Errorf("needle %q matched", needle)
		}
	}
}

func TestMatchTextDoesNotSpanTwoFields(t *testing.T) {
	src := LogSource{ID: "cd", Label: "ab"}
	if matchText(searchText(&src), foldNeedle("bc")) {
		t.Fatal("a needle matched across the end of the label and the start of the id")
	}
}

func TestMatchWhereAcceptsAnyValueOfAFilterAndRequiresEveryFilter(t *testing.T) {
	labels := map[string]string{"pod": "web-1", "container": "nginx"}
	cases := []struct {
		name  string
		where []DimensionFilter
		want  bool
	}{
		{"no filter", nil, true},
		{"one of the values", []DimensionFilter{{Key: "pod", Values: []string{"web-2", "web-1"}}}, true},
		{"none of the values", []DimensionFilter{{Key: "pod", Values: []string{"web-2", "web-3"}}}, false},
		{"both keys hold", []DimensionFilter{
			{Key: "pod", Values: []string{"web-1"}}, {Key: "container", Values: []string{"nginx", "sidecar"}},
		}, true},
		{"one key fails", []DimensionFilter{
			{Key: "pod", Values: []string{"web-1"}}, {Key: "container", Values: []string{"sidecar"}},
		}, false},
		{"values are exact", []DimensionFilter{{Key: "pod", Values: []string{"WEB-1"}}}, false},
		{"two filters on one key are both required", []DimensionFilter{
			{Key: "pod", Values: []string{"web-1", "web-2"}}, {Key: "pod", Values: []string{"web-2"}},
		}, false},
	}
	for _, c := range cases {
		if got := matchWhere(labels, c.where); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestMatchWhereOnAMissingKeyFailsAPositiveFilterAndPassesANotFilter(t *testing.T) {
	labels := map[string]string{"pod": "web-1"}
	if matchWhere(labels, []DimensionFilter{{Key: "node", Values: []string{"a"}}}) {
		t.Error("a source without the key passed a positive filter")
	}
	if !matchWhere(labels, []DimensionFilter{{Key: "node", Values: []string{"a"}, Not: true}}) {
		t.Error("a source without the key failed a Not filter")
	}
	if matchWhere(labels, []DimensionFilter{{Key: "pod", Values: []string{"web-1"}, Not: true}}) {
		t.Error("a Not filter kept a source whose value it names")
	}
	if !matchWhere(labels, []DimensionFilter{{Key: "pod", Values: []string{"web-2"}, Not: true}}) {
		t.Error("a Not filter dropped a source whose value it does not name")
	}
}

func TestMatchWhereWithNoValueKeepsNothingPositiveAndEverythingNegated(t *testing.T) {
	labels := map[string]string{"pod": "web-1"}
	if matchWhere(labels, []DimensionFilter{{Key: "pod"}}) {
		t.Error("a positive filter with no value kept a source")
	}
	if !matchWhere(labels, []DimensionFilter{{Key: "pod", Not: true}}) {
		t.Error("a Not filter with no value dropped a source")
	}
}

func selectedBy(t *testing.T, sel SourceSelection, id string, src LogSource) bool {
	t.Helper()
	m, err := compileSelection(sel)
	if err != nil {
		t.Fatal(err)
	}
	return m.selected(SourceRef{ID: id}, &src, searchText(&src))
}

func TestRuleKeepsASourceThatSatisfiesEveryPartThatIsSet(t *testing.T) {
	src := webSource()
	src.Default = true
	cases := []struct {
		name string
		rule SourceRule
		want bool
	}{
		{"empty rule keeps everything", SourceRule{}, true},
		{"defaults only keeps a default source", SourceRule{DefaultsOnly: true}, true},
		{"text", SourceRule{Text: "NGINX"}, true},
		{"text that fails", SourceRule{Text: "redis"}, false},
		{"where", SourceRule{Where: []DimensionFilter{{Key: "node", Values: []string{"node-A"}}}}, true},
		{"every part", SourceRule{
			DefaultsOnly: true, Text: "nginx", Where: []DimensionFilter{{Key: "pod", Values: []string{"web-7d9"}}},
		}, true},
		{"one part fails", SourceRule{
			DefaultsOnly: true, Text: "nginx", Where: []DimensionFilter{{Key: "pod", Values: []string{"web-0"}}},
		}, false},
	}
	for _, c := range cases {
		if got := selectedBy(t, SourceSelection{Rules: []SourceRule{c.rule}}, src.ID, src); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	other := webSource() // not inside the default rule
	if selectedBy(t, DefaultSelection(), other.ID, other) {
		t.Error("the default selection kept a source outside the default rule")
	}
}

func TestSelectionRulesAreAlternativesIncludePinsAndExcludeWins(t *testing.T) {
	src := webSource()
	ref := SourceRef{ID: src.ID}
	rules := []SourceRule{{Text: "redis"}, {Text: "nginx"}}
	if !selectedBy(t, SourceSelection{Rules: rules}, src.ID, src) {
		t.Error("a source kept by the second rule was not selected")
	}
	if !selectedBy(t, SourceSelection{Include: []SourceRef{ref}}, src.ID, src) {
		t.Error("an included source was not selected")
	}
	if selectedBy(t, SourceSelection{Rules: []SourceRule{{Text: "nginx"}}, Exclude: []SourceRef{ref}}, src.ID, src) {
		t.Error("an excluded source was selected by a rule")
	}
	if selectedBy(t, SourceSelection{Include: []SourceRef{ref}, Exclude: []SourceRef{ref}}, src.ID, src) {
		t.Error("an excluded source was selected because it is included")
	}
	if selectedBy(t, SourceSelection{}, src.ID, src) {
		t.Error("a selection with no rule and no include selected a source")
	}
	m, err := compileSelection(SourceSelection{Include: []SourceRef{ref}})
	if err != nil {
		t.Fatal(err)
	}
	if !m.pinned(ref) || m.pinned(SourceRef{ID: "other"}) || m.pinned(SourceRef{Origin: 1, ID: src.ID}) {
		t.Error("pinned does not follow the include list")
	}
}

func TestSelectionHoldsAtMostFiveThousandRefs(t *testing.T) {
	refs := func(n int) []SourceRef {
		out := make([]SourceRef, n)
		for i := range out {
			out[i] = SourceRef{ID: string(rune('a'+i%26)) + string(rune(i))}
		}
		return out
	}
	if _, err := compileSelection(SourceSelection{Include: refs(3000), Exclude: refs(2000)}); err != nil {
		t.Fatalf("5000 refs refused: %v", err)
	}
	_, err := compileSelection(SourceSelection{Include: refs(3000), Exclude: refs(2001)})
	if code := resourcev2.ErrorCode(err); code != "RESOURCE_LIMIT" {
		t.Fatalf("5001 refs: got %q (%v), want RESOURCE_LIMIT", code, err)
	}
}
