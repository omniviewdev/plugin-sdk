package logsv2

import (
	"maps"
	"slices"
	"strings"
)

// MaxSelectionRefs bounds Include plus Exclude of one selection.
const MaxSelectionRefs = 5000

// DimensionFilter keeps the sources whose label Key is one of Values (or, with Not, is none
// of them). Values are alternatives: OR. A source without the key fails a positive filter and
// passes a Not filter. A positive filter with no value keeps nothing; a Not filter with no
// value keeps everything.
type DimensionFilter struct {
	Key    string
	Values []string
	Not    bool
}

// SourceRule keeps the sources that satisfy every part that is set: DefaultsOnly keeps the
// sources inside the default rule, Text is a case-insensitive substring of the source's
// label, id or dimension value, and every filter of Where holds (AND across filters). A
// rule with no part set keeps every source.
type SourceRule struct {
	DefaultsOnly bool
	Text         string
	Where        []DimensionFilter
}

// SourceSelection says which sources of a session are selected: not excluded and either
// included, which pins them, or kept by a rule (the rules are alternatives: OR). Exclude
// wins over everything. A selection with no rule is fixed: sources that join the catalog
// later are not selected. Include plus Exclude hold at most MaxSelectionRefs refs. The zero
// selection selects nothing, and so does an absent one on the wire: UpdateSelection with it
// deselects every source and stops every stream, and a session created with it streams nothing.
// DefaultSelection is the one for the sources inside the default rule.
type SourceSelection struct {
	Rules   []SourceRule
	Include []SourceRef
	Exclude []SourceRef
}

// DefaultSelection is the selection of the sources inside the default rule. A host sends it for a
// session that is to show its default sources: a session that is given no selection selects none.
func DefaultSelection() SourceSelection {
	return SourceSelection{Rules: []SourceRule{{DefaultsOnly: true}}}
}

// compiledRule is a SourceRule with its needle folded once.
type compiledRule struct {
	defaultsOnly bool
	needle       string
	where        []DimensionFilter
}

// matcher is a compiled SourceSelection.
type matcher struct {
	rules   []compiledRule
	include map[SourceRef]struct{}
	exclude map[SourceRef]struct{}
}

// foldNeedle prepares a text to be matched.
func foldNeedle(s string) string { return strings.ToLower(s) }

// searchText is the text a source is searched in: its label, id and dimension values,
// folded, with a separator between them so that a needle does not match across two fields.
func searchText(src *LogSource) string {
	var b strings.Builder
	b.WriteString(src.Label)
	b.WriteByte(0)
	b.WriteString(src.ID)
	for _, v := range src.Labels {
		b.WriteByte(0)
		b.WriteString(v)
	}
	return strings.ToLower(b.String())
}

// matchText reports whether text, from searchText, holds needle, from foldNeedle.
func matchText(text, needle string) bool { return strings.Contains(text, needle) }

// matchWhere reports whether labels satisfy every filter.
func matchWhere(labels map[string]string, where []DimensionFilter) bool {
	for i := range where {
		if !matchFilter(labels, &where[i]) {
			return false
		}
	}
	return true
}

func matchFilter(labels map[string]string, f *DimensionFilter) bool {
	value, has := labels[f.Key]
	listed := has && slices.Contains(f.Values, value)
	return listed != f.Not
}

// compileSelection prepares a selection for matching, and refuses one that is too large.
func compileSelection(sel SourceSelection) (*matcher, error) {
	if len(sel.Include)+len(sel.Exclude) > MaxSelectionRefs {
		return nil, resourceError("RESOURCE_LIMIT", "A selection names too many sources.")
	}
	m := &matcher{
		rules:   make([]compiledRule, len(sel.Rules)),
		include: make(map[SourceRef]struct{}, len(sel.Include)),
		exclude: make(map[SourceRef]struct{}, len(sel.Exclude)),
	}
	for i, r := range sel.Rules {
		m.rules[i] = compiledRule{defaultsOnly: r.DefaultsOnly, needle: foldNeedle(r.Text), where: r.Where}
	}
	for _, ref := range sel.Include {
		m.include[ref] = struct{}{}
	}
	for _, ref := range sel.Exclude {
		m.exclude[ref] = struct{}{}
	}
	return m, nil
}

// matches reports whether the source satisfies every part of the rule.
func (r *compiledRule) matches(src *LogSource, text string) bool {
	return (!r.defaultsOnly || src.Default) && matchText(text, r.needle) && matchWhere(src.Labels, r.where)
}

// selected reports whether the selection covers the source.
func (m *matcher) selected(ref SourceRef, src *LogSource, text string) bool {
	if _, excluded := m.exclude[ref]; excluded {
		return false
	}
	if _, included := m.include[ref]; included {
		return true
	}
	for i := range m.rules {
		if m.rules[i].matches(src, text) {
			return true
		}
	}
	return false
}

// pinned reports whether the selection includes the source.
func (m *matcher) pinned(ref SourceRef) bool {
	_, included := m.include[ref]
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
			!slices.EqualFunc(a.where, b.where, func(x, y DimensionFilter) bool {
				return x.Key == y.Key && x.Not == y.Not && slices.Equal(x.Values, y.Values)
			}) {
			return false
		}
	}
	return true
}
