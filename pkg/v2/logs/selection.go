package logsv2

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
// later are not selected. Include plus Exclude hold at most MaxSelectionRefs refs.
type SourceSelection struct {
	Rules   []SourceRule
	Include []SourceRef
	Exclude []SourceRef
}

// DefaultSelection is the selection of a session that has not been given one: the sources
// inside the default rule.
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
func foldNeedle(s string) string { return s }

// searchText is the text a source is searched in: its label, id and dimension values,
// folded.
func searchText(src *LogSource) string { return "" }

// matchText reports whether text, from searchText, holds needle, from foldNeedle.
func matchText(text, needle string) bool { return false }

// matchWhere reports whether labels satisfy every filter.
func matchWhere(labels map[string]string, where []DimensionFilter) bool { return false }

// compileSelection prepares a selection for matching, and refuses one that is too large.
func compileSelection(sel SourceSelection) (*matcher, error) { return &matcher{}, nil }

// selected reports whether the selection covers the source.
func (m *matcher) selected(ref SourceRef, src *LogSource, text string) bool { return false }

// pinned reports whether the selection includes the source.
func (m *matcher) pinned(ref SourceRef) bool { return false }
