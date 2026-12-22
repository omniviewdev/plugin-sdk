package logs

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

func podEntry(id, label string, labels map[string]string, def bool) *entry {
	return newEntry(LogSource{ID: id, Label: label, Labels: labels, Default: def})
}

func TestMatchTextIsACaseInsensitiveSubstringOfLabelIDAndDimensionValues(t *testing.T) {
	e := podEntry("pod-1/app", "Pod One / App", map[string]string{"namespace": "Kube-System"}, true)
	for _, needle := range []string{"one", "POD-1", "kube-sys", "", "APP"} {
		require.True(t, matchText(e.text, foldNeedle(needle)), needle)
	}
	for _, needle := range []string{"two", "namespace"} {
		require.False(t, matchText(e.text, foldNeedle(needle)), needle)
	}
}

func TestMatchTextDoesNotSpanTwoFields(t *testing.T) {
	e := podEntry("id", "label", map[string]string{"k": "value"}, true)
	require.False(t, matchText(e.text, foldNeedle("labelid")))
	require.False(t, matchText(e.text, foldNeedle("idvalue")))
}

func TestMatchWhereAcceptsAnyValueOfAFilterAndRequiresEveryFilter(t *testing.T) {
	labels := map[string]string{"ns": "a", "c": "app"}
	in := func(key string, values ...string) signals.DimensionFilter {
		return signals.DimensionFilter{Key: key, Values: values}
	}
	require.True(t, matchWhere(labels, []signals.DimensionFilter{in("ns", "b", "a")}))
	require.True(t, matchWhere(labels, []signals.DimensionFilter{in("ns", "a"), in("c", "app")}))
	require.False(t, matchWhere(labels, []signals.DimensionFilter{in("ns", "a"), in("c", "other")}))
}

func TestMatchWhereOnAMissingKeyFailsAPositiveFilterAndPassesANotFilter(t *testing.T) {
	labels := map[string]string{"ns": "a"}
	require.False(t, matchWhere(labels, []signals.DimensionFilter{{Key: "absent", Values: []string{"x"}}}))
	require.True(t, matchWhere(labels, []signals.DimensionFilter{{Key: "absent", Values: []string{"x"}, Not: true}}))
	require.True(t, matchWhere(labels, []signals.DimensionFilter{{Key: "ns", Values: []string{"b"}, Not: true}}))
	require.False(t, matchWhere(labels, []signals.DimensionFilter{{Key: "ns", Values: []string{"a"}, Not: true}}))
}

func TestMatchWhereWithNoValueKeepsNothingPositiveAndEverythingNegated(t *testing.T) {
	labels := map[string]string{"ns": "a"}
	require.False(t, matchWhere(labels, []signals.DimensionFilter{{Key: "ns"}}))
	require.True(t, matchWhere(labels, []signals.DimensionFilter{{Key: "ns", Not: true}}))
}

func TestSelectionRulesAreAlternativesIncludePinsAndExcludeWins(t *testing.T) {
	a := podEntry("a", "alpha", map[string]string{"ns": "x"}, true)
	b := podEntry("b", "beta", map[string]string{"ns": "y"}, false)
	c := podEntry("c", "gamma", map[string]string{"ns": "z"}, true)
	cases := map[string]struct {
		sel                 signals.Selection
		wantA, wantB, wantC bool
		pinnedB             bool
	}{
		"nothing":  {sel: signals.Selection{}},
		"defaults": {sel: signals.DefaultSelection(), wantA: true, wantC: true},
		"two rules": {
			sel: signals.Selection{Rules: []signals.SourceRule{{Text: "alp"}, {Text: "bet"}}}, wantA: true, wantB: true,
		},
		"include pins": {sel: signals.Selection{Include: []string{"b"}}, wantB: true, pinnedB: true},
		"exclude wins": {
			sel:   signals.Selection{Rules: []signals.SourceRule{{}}, Include: []string{"a"}, Exclude: []string{"a", "c"}},
			wantB: true,
		},
		"a fixed one": {sel: signals.Selection{Include: []string{"a"}}, wantA: true},
		"a filter rule": {
			sel: signals.Selection{Rules: []signals.SourceRule{
				{Where: []signals.DimensionFilter{{Key: "ns", Values: []string{"y", "z"}}}},
			}},
			wantB: true, wantC: true,
		},
		"a rule's parts": {
			sel: signals.Selection{Rules: []signals.SourceRule{{DefaultsOnly: true, Text: "gam"}}}, wantC: true,
		},
	}
	for name, tc := range cases {
		m, err := compileSelection(tc.sel)
		require.NoError(t, err, name)
		require.Equal(t, tc.wantA, m.selected(a), name)
		require.Equal(t, tc.wantB, m.selected(b), name)
		require.Equal(t, tc.wantC, m.selected(c), name)
		require.Equal(t, tc.pinnedB, m.pinned("b"), name)
	}
}

// A selection names sources by id, and a source that the catalog does not list is not one that it can reach: what the
// selection matches is the sources that the resolver gave, whatever the ids that it names.
func TestASelectionNeverSelectsASourceThatTheCatalogDoesNotList(t *testing.T) {
	m, err := compileSelection(signals.Selection{
		Include: []string{"not listed"}, Rules: []signals.SourceRule{{Text: "zzz"}},
	})
	require.NoError(t, err)
	for _, e := range []*entry{podEntry("a", "alpha", nil, true), podEntry("b", "beta", nil, false)} {
		require.False(t, m.selected(e))
	}
	require.True(t, m.pinned("not listed"), "it waits for a source that joins the catalog with that id")
}

func TestTheSelectionCapsHold(t *testing.T) {
	refs := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = "ref-" + strconv.Itoa(i)
		}
		return out
	}
	_, err := compileSelection(signals.Selection{Include: refs(3000), Exclude: refs(2000)})
	require.NoError(t, err, "5,000 references")
	_, err = compileSelection(signals.Selection{Include: refs(3000), Exclude: refs(2001)})
	require.Error(t, err, "5,001")
	var coded *signals.Error
	require.ErrorAs(t, err, &coded)
	require.Equal(t, signals.RuleRequest, coded.Rule)
	_, err = compileSelection(signals.Selection{Rules: make([]signals.SourceRule, signals.MaxSelectionRules+1)})
	require.Error(t, err)
	long := string(make([]byte, signals.MaxSelectionTextBytes+1))
	_, err = compileSelection(signals.Selection{Rules: []signals.SourceRule{{Text: long}}})
	require.Error(t, err)
	_, err = compileSelection(signals.Selection{Include: []string{""}})
	require.Error(t, err, "an empty id")
	m1, _ := compileSelection(signals.DefaultSelection())
	m2, _ := compileSelection(signals.DefaultSelection())
	require.True(t, m1.equal(m2))
	m3, _ := compileSelection(signals.Selection{})
	require.False(t, m1.equal(m3))
}
