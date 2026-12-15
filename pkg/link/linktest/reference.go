package linktest

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/link"
)

// Evaluate joins a scenario as it is at the tick of an expectation, by the rules of its case, and says the links a
// read of it makes. It is the reference of the cases: a join that is the history's, or the host's over what is live,
// runs [Run] with its own [Evaluator] and must say what Evaluate says. It holds no state and writes nothing.
//
// A reference joins at most [MaxLinksPerReference] holders, the first by the name of the resource, and the cut is
// counted. The cut is made when the read starts from the resource that refers, and when it starts from no resource at
// all: the reverse side, from a holder, never caps the resources that refer to it. Two holders of one value of an
// exclusive kind are one link, and it says Conflict when they disagree on the value of another exclusive kind that
// both hold. A resource outside the reach is a stub, and a link to it says no value.
func Evaluate(t testing.TB, c Case, s Scenario, e Expectation) Result {
	t.Helper()
	table, err := c.Table()
	if err != nil {
		t.Fatalf("the kinds of %q are not valid: %v", c.Name, err)
	}
	w := world{c: c, e: e, table: table, resources: slices.Clone(s.Resources), cuts: map[string]int{}}
	slices.SortFunc(w.resources, func(a, b Resource) int { return strings.Compare(a.ref(), b.ref()) })

	var result Result
	for _, r := range w.resources {
		result.Carried = append(result.Carried, Carried{Resource: r.ID, Keys: len(w.keys(r))})
	}
	for _, rule := range c.Rules {
		switch rule.Join {
		case RuleReference:
			result.Links = append(result.Links, w.reference(rule)...)
		case RuleHolders:
			result.Links = append(result.Links, w.holders(rule)...)
		case RulePair:
			result.Links = append(result.Links, w.pair(rule)...)
		}
	}
	result.Links = w.filter(result.Links)
	for _, rule := range slices.Sorted(maps.Keys(w.cuts)) {
		result.Cuts = append(result.Cuts, Cut{Rule: rule, Count: w.cuts[rule]})
	}
	return result
}

// world is a scenario at a tick.
type world struct {
	c         Case
	e         Expectation
	table     *link.Table
	resources []Resource
	cuts      map[string]int
}

// keys returns the keys a resource carries at the tick, the first MaxKeysPerResource of them.
func (w *world) keys(r Resource) []link.Key {
	var keys []link.Key
	for _, k := range r.Keys {
		if k.Active(w.e.At) && len(keys) < link.MaxKeysPerResource {
			keys = append(keys, k.Key)
		}
	}
	return keys
}

// holds reports whether the resource holds a value of a kind at the tick.
func (w *world) holds(r Resource, kind, value string) bool {
	return slices.ContainsFunc(
		w.keys(r),
		func(k link.Key) bool { return !k.Refers() && k.Kind == kind && k.Value == value },
	)
}

// values returns the values of a kind that the resource holds.
func (w *world) values(r Resource, kind string) []string {
	var values []string
	for _, k := range w.keys(r) {
		if !k.Refers() && k.Kind == kind {
			values = append(values, k.Value)
		}
	}
	return values
}

func (w *world) newLink(rule Rule, from, to Resource, key link.Key) Link {
	l := Link{From: from.ID, To: to.ID, Relationship: rule.Relationship, Sense: rule.Sense,
		Via: Via{
			Kind:     key.Kind,
			Value:    key.Value,
			Rule:     rule.Name,
			Strength: rule.Strength,
			With:     nil,
			Withheld: false,
		}}
	if rule.Sense == SenseInverse {
		l.From, l.To = to.ID, from.ID
	}
	return l
}

// reference joins each reference of the kind and relationship of the rule to the first holders of its value.
func (w *world) reference(rule Rule) []Link {
	var links []Link
	for _, r := range w.resources {
		for _, k := range w.keys(r) {
			if !k.Refers() || k.Kind != rule.Kind || k.Relationship != rule.Relationship {
				continue
			}
			holders := w.holdersOf(r, k)
			if len(holders) > MaxLinksPerReference && (w.e.Root == "" || w.e.Root == r.ID) {
				w.cuts[rule.Name] += len(holders) - MaxLinksPerReference
				holders = holders[:MaxLinksPerReference]
			}
			for _, h := range holders {
				links = append(links, w.newLink(rule, r, h, k))
			}
		}
	}
	return links
}

// holdersOf returns the resources other than r that hold the value that the key of r refers to, in the order of their
// names.
func (w *world) holdersOf(r Resource, k link.Key) []Resource {
	var holders []Resource
	for _, h := range w.resources {
		if h.ID != r.ID && w.holds(h, k.Kind, k.Value) {
			holders = append(holders, h)
		}
	}
	return holders
}

// holders joins two holders of one value of an exclusive kind.
func (w *world) holders(rule Rule) []Link {
	var links []Link
	for i, a := range w.resources {
		for _, b := range w.resources[i+1:] {
			for _, value := range w.values(a, rule.Kind) {
				if !w.holds(b, rule.Kind, value) {
					continue
				}
				l := w.newLink(rule, a, b, link.Key{Kind: rule.Kind, Value: value, Relationship: ""})
				l.Conflict = w.disagree(a, b, rule.Kind)
				links = append(links, l)
				break
			}
		}
	}
	return links
}

// disagree reports whether two holders of the kind hold different values of another exclusive kind.
func (w *world) disagree(a, b Resource, except string) bool {
	for _, kind := range w.table.Kinds() {
		if kind.Cardinality != link.Exclusive || kind.Name == except {
			continue
		}
		valuesA, valuesB := w.values(a, kind.Name), w.values(b, kind.Name)
		if len(valuesA) > 0 && len(valuesB) > 0 &&
			!slices.ContainsFunc(valuesA, func(v string) bool { return slices.Contains(valuesB, v) }) {
			return true
		}
	}
	return false
}

// pair joins two holders of one value of each of the two kinds of the rule.
func (w *world) pair(rule Rule) []Link {
	var links []Link
	for i, a := range w.resources {
		for _, b := range w.resources[i+1:] {
			if l, ok := w.pairLink(rule, a, b); ok {
				links = append(links, l)
			}
		}
	}
	return links
}

func (w *world) pairLink(rule Rule, a, b Resource) (Link, bool) {
	for _, first := range w.values(a, rule.Kind) {
		if !w.holds(b, rule.Kind, first) {
			continue
		}
		for _, second := range w.values(a, rule.With) {
			if w.holds(b, rule.With, second) {
				l := w.newLink(rule, a, b, link.Key{Kind: rule.Kind, Value: first, Relationship: ""})
				l.Via.With = &link.Key{Kind: rule.With, Value: second, Relationship: ""}
				return l, true
			}
		}
	}
	return Link{}, false
}

// filter applies what a read leaves out and what it hides: the reach, the sensitive kinds, the mode and the root.
func (w *world) filter(links []Link) []Link {
	outside := map[string]bool{}
	for _, r := range w.resources {
		outside[r.ID] = r.Outside
	}
	var out []Link
	for _, l := range links {
		switch {
		case outside[l.From] && outside[l.To]:
			continue
		case w.e.Mode == ModeStrong && l.Via.Strength == link.Weak:
			continue
		case w.e.Root != "" && l.From != w.e.Root && l.To != w.e.Root:
			continue
		}
		if outside[l.From] || outside[l.To] {
			l.Stub, l.Via.Withheld = true, true
		}
		if slices.Contains(w.c.Sensitive, l.Via.Kind) {
			l.Via.Withheld = true
		}
		if l.Via.Withheld {
			l.Via.Value, l.Via.With = "", nil
		}
		out = append(out, l)
	}
	return out
}
