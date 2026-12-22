package logs

import (
	"maps"
	"slices"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// compiledRule is a signals.SourceRule with its needle folded once.
type compiledRule struct {
	defaultsOnly bool
	needle       string
	where        []signals.DimensionFilter
}

// matcher is a compiled selection. It matches the sources of the catalog that a resolver listed and nothing else: the
// ids that a selection includes or excludes only decide about a source of the catalog that has such an id, so a
// selection cannot reach a source that the catalog does not list.
type matcher struct {
	rules   []compiledRule
	include map[string]struct{}
	exclude map[string]struct{}
}

// foldNeedle prepares a text to be matched.
func foldNeedle(s string) string { return strings.ToLower(s) }

// searchText is the text a source is searched in: its label, id and dimension values, folded, with a separator between
// them so that a needle does not match across two fields. The values are in the order of their keys, so that the text
// is the same for the same source.
func searchText(src *LogSource) string {
	var b strings.Builder
	b.WriteString(src.Label)
	b.WriteByte(0)
	b.WriteString(src.ID)
	for _, key := range slices.Sorted(maps.Keys(src.Labels)) {
		b.WriteByte(0)
		b.WriteString(src.Labels[key])
	}
	return strings.ToLower(b.String())
}

// matchText reports whether text, from searchText, holds needle, from foldNeedle.
func matchText(text, needle string) bool { return strings.Contains(text, needle) }

// matchWhere reports whether labels satisfy every filter.
func matchWhere(labels map[string]string, where []signals.DimensionFilter) bool {
	for i := range where {
		if !matchFilter(labels, &where[i]) {
			return false
		}
	}
	return true
}

func matchFilter(labels map[string]string, f *signals.DimensionFilter) bool {
	value, has := labels[f.Key]
	listed := has && slices.Contains(f.Values, value)
	return listed != f.Not
}

// compileSelection prepares a selection for matching. The selection comes from the host: it is checked against its
// caps first (signals.Selection.Validate: the rules, the filters, the values, the references and the bytes of its
// texts), and the refusal is the one that the check makes, which says nothing of what the selection held.
func compileSelection(sel signals.Selection) (*matcher, error) {
	if err := sel.Validate(); err != nil {
		return nil, err
	}
	m := &matcher{
		rules:   make([]compiledRule, len(sel.Rules)),
		include: make(map[string]struct{}, len(sel.Include)),
		exclude: make(map[string]struct{}, len(sel.Exclude)),
	}
	for i, r := range sel.Rules {
		m.rules[i] = compiledRule{defaultsOnly: r.DefaultsOnly, needle: foldNeedle(r.Text), where: r.Where}
	}
	for _, id := range sel.Include {
		m.include[id] = struct{}{}
	}
	for _, id := range sel.Exclude {
		m.exclude[id] = struct{}{}
	}
	return m, nil
}

// matches reports whether the source satisfies every part of the rule.
func (r *compiledRule) matches(e *entry) bool {
	return (!r.defaultsOnly || e.src.Default) && matchText(e.text, r.needle) && matchWhere(e.src.Labels, r.where)
}

// selected reports whether the selection covers the source.
func (m *matcher) selected(e *entry) bool {
	if _, excluded := m.exclude[e.src.ID]; excluded {
		return false
	}
	if _, included := m.include[e.src.ID]; included {
		return true
	}
	for i := range m.rules {
		if m.rules[i].matches(e) {
			return true
		}
	}
	return false
}

// pinned reports whether the selection includes the source.
func (m *matcher) pinned(id string) bool {
	_, included := m.include[id]
	return included
}

// equal reports whether two compiled selections select the same way.
func (m *matcher) equal(o *matcher) bool {
	if len(m.rules) != len(o.rules) || !maps.Equal(m.include, o.include) || !maps.Equal(m.exclude, o.exclude) {
		return false
	}
	for i := range m.rules {
		a, b := &m.rules[i], &o.rules[i]
		if a.defaultsOnly != b.defaultsOnly || a.needle != b.needle ||
			!slices.EqualFunc(a.where, b.where, func(x, y signals.DimensionFilter) bool {
				return x.Key == y.Key && x.Not == y.Not && slices.Equal(x.Values, y.Values)
			}) {
			return false
		}
	}
	return true
}
