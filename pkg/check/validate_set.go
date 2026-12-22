package check

import (
	"cmp"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
)

// entry is one check of the set.
type entry struct {
	check *Check
	// label is what an issue of the check calls it: its id when the id is well formed, and its position otherwise. The
	// position is the one thing about a check that the pack did not choose.
	label string
	// skipped says the check is of a pack of another schema, which takes no part in what joins the checks.
	skipped bool
}

// linkKey names one link of cause of one check of the set.
type linkKey struct{ at, explain int }

// levelKey names one findings binding of one check of the set.
type levelKey struct {
	at      int
	binding string
}

// setIndex is what the rules that join the checks of a set need: the checks by class, the links of cause that are
// part of a cycle and the findings bindings that read the findings of a check that reads findings.
type setIndex struct {
	entries []entry
	// byClass holds the positions of the checks that have a class, in the order of their classes.
	byClass []int
	cyclic  map[linkKey]bool
	leveled map[levelKey]bool
}

// indexSet reads the checks that Validate checks: the first MaxChecksPerPack of each pack.
func indexSet(packs []Pack) *setIndex {
	s := &setIndex{entries: nil, byClass: nil, cyclic: make(map[linkKey]bool), leveled: make(map[levelKey]bool)}
	for i := range packs {
		count := min(len(packs[i].Checks), MaxChecksPerPack)
		for j := range count {
			c := &packs[i].Checks[j]
			label := c.ID
			if !wellFormedID(label) {
				label = "packs[" + strconv.Itoa(i) + "].checks[" + strconv.Itoa(j) + "]"
			}
			skipped := packs[i].Schema != PackSchema
			if c.Class != "" && !skipped {
				s.byClass = append(s.byClass, len(s.entries))
			}
			s.entries = append(s.entries, entry{check: c, label: label, skipped: skipped})
		}
	}
	slices.SortStableFunc(s.byClass, func(a, b int) int {
		return cmp.Compare(s.entries[a].check.Class, s.entries[b].check.Class)
	})
	return s
}

// matching returns the positions of the checks whose class the pattern names: the class itself, or every class that
// begins with the prefix of a pattern that ends in .*. The slice is a part of the index and the caller must not change
// it.
func (s *setIndex) matching(pattern string) []int { return s.classRange(s.byClass, pattern) }

// classRange returns the part of list, which holds positions of checks in the order of their classes, whose classes the
// pattern names. The classes of a prefix and of an exact class sit together in that order, since no class holds a
// slash. It takes two binary searches.
func (s *setIndex) classRange(list []int, pattern string) []int {
	lower, upper := pattern, pattern+"\x00"
	if prefix, glob := strings.CutSuffix(pattern, classGlob); glob {
		lower, upper = prefix+".", prefix+"/"
	}
	classAt := func(i int) string { return s.entries[list[i]].check.Class }
	from := sort.Search(len(list), func(i int) bool { return classAt(i) >= lower })
	to := sort.Search(len(list), func(i int) bool { return classAt(i) >= upper })
	return list[from:to]
}

// analyze finds the links of cause that are part of a cycle and the findings bindings that break the rule of levels.
// The work is the size of the set and of what each list names, and never the product of two lists of checks: a link
// of cause reaches a range of the checks by class, which is visited once, and a findings binding looks up what it
// names in an index. Every list is cut to its limit first, so the work has a bound for any set that Validate takes.
func (s *setIndex) analyze() {
	s.findCycles()
	s.findLevels()
}

// targets holds, for each link of cause of each check, the checks that the link reaches.
type targets map[linkKey][]int

// findCycles marks every link of cause that is part of a cycle of causes, one where a check is the cause of a
// finding that, by other links, causes a finding of the first. A link from a check to its own class is one.
func (s *setIndex) findCycles() {
	reached := make(targets)
	for at := range s.entries {
		explains := s.entries[at].check.Explains
		for i := range explains[:min(len(explains), MaxExplains)] {
			class := explains[i].Class
			if len(class) > MaxClassBytes || !isClassPattern(class) {
				continue
			}
			reached[linkKey{at: at, explain: i}] = s.matching(class)
		}
	}
	component := s.components(reached)
	for key, found := range reached {
		for _, to := range found {
			if component[to] == component[key.at] {
				s.cyclic[key] = true
				break
			}
		}
	}
}

// components numbers the strongly connected components of the graph of the links of cause, by Tarjan's algorithm. Two
// checks that have the same number are on a common cycle, and so is a check with a link to itself.
func (s *setIndex) components(reached targets) []int {
	const unvisited = -1
	index, low, component := make([]int, len(s.entries)), make([]int, len(s.entries)), make([]int, len(s.entries))
	for i := range index {
		index[i], component[i] = unvisited, unvisited
	}
	var stack []int
	counter, components := 0, 0
	var connect func(v int)
	connect = func(v int) {
		index[v], low[v] = counter, counter
		counter++
		stack = append(stack, v)
		explains := s.entries[v].check.Explains
		for i := range explains[:min(len(explains), MaxExplains)] {
			for _, w := range reached[linkKey{at: v, explain: i}] {
				switch {
				case index[w] == unvisited:
					connect(w)
					low[v] = min(low[v], low[w])
				case component[w] == unvisited:
					low[v] = min(low[v], index[w])
				}
			}
		}
		if low[v] != index[v] {
			return
		}
		for {
			w := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			component[w] = components
			if w == v {
				break
			}
		}
		components++
	}
	for v := range s.entries {
		if index[v] == unvisited {
			connect(v)
		}
	}
	return component
}

// readers indexes the checks that have a findings binding, which are the checks that a findings binding may not read.
type readers struct {
	all []int
	// byID holds the readers by id. An id that two checks share holds both.
	byID map[string][]int
	// bySeverity holds the readers that have a class, in the order of their classes, by the severity of their findings.
	bySeverity map[severity.Severity][]int
	// ofSeverity counts the readers by severity.
	ofSeverity map[severity.Severity]int
}

func (s *setIndex) readers() *readers {
	r := &readers{
		all: nil, byID: make(map[string][]int), bySeverity: make(map[severity.Severity][]int),
		ofSeverity: make(map[severity.Severity]int),
	}
	isReader := make([]bool, len(s.entries))
	for at := range s.entries {
		if c := s.entries[at].check; !s.entries[at].skipped && hasFindings(c.Bind) {
			isReader[at] = true
			r.all = append(r.all, at)
			r.byID[c.ID] = append(r.byID[c.ID], at)
			r.ofSeverity[c.Severity]++
		}
	}
	for _, at := range s.byClass {
		if isReader[at] {
			c := s.entries[at].check
			r.bySeverity[c.Severity] = append(r.bySeverity[c.Severity], at)
		}
	}
	return r
}

// findLevels marks every findings binding that can read the findings of a check that has a findings binding itself.
// Findings are read one level deep: a finding that is made from findings is not an input of another.
func (s *setIndex) findLevels() {
	r := s.readers()
	for _, at := range r.all {
		bind := s.entries[at].check.Bind
		for _, name := range slices.Sorted(maps.Keys(bind)) {
			if f := bind[name].Findings; f != nil && s.readsReader(r, f) {
				s.leveled[levelKey{at: at, binding: name}] = true
			}
		}
	}
}

// readsReader reports whether a findings binding can read the findings of a reader. It cuts each filter of the binding
// to its limit and looks up what the filters name: the checks by id, or the readers of each severity by class.
func (s *setIndex) readsReader(r *readers, f *FindingsBinding) bool {
	bound := FindingsBinding{
		Of:         f.Of,
		Classes:    f.Classes[:min(len(f.Classes), MaxFilterItems)],
		Checks:     f.Checks[:min(len(f.Checks), MaxFilterItems)],
		Severities: f.Severities[:min(len(f.Severities), MaxFilterItems)],
	}
	if len(bound.Checks) > 0 {
		for _, id := range bound.Checks {
			if slices.ContainsFunc(r.byID[id], func(at int) bool { return bound.matches(s.entries[at].check) }) {
				return true
			}
		}
		return false
	}
	for _, step := range severity.All() {
		if len(bound.Severities) > 0 && !slices.Contains(bound.Severities, step) {
			continue
		}
		if len(bound.Classes) == 0 && r.ofSeverity[step] > 0 {
			return true
		}
		if slices.ContainsFunc(bound.Classes, func(pattern string) bool {
			return len(s.classRange(r.bySeverity[step], pattern)) > 0
		}) {
			return true
		}
	}
	return false
}

// hasFindings reports whether one of the bindings reads findings.
func hasFindings(bind map[string]Binding) bool {
	for _, b := range bind {
		if b.Findings != nil {
			return true
		}
	}
	return false
}

// matches reports whether the findings of a check can pass the filters of the binding: the check is one that it names,
// its class is one that it names and its severity is one that it names, where it names any.
func (f *FindingsBinding) matches(c *Check) bool {
	if len(f.Checks) > 0 && !slices.Contains(f.Checks, c.ID) {
		return false
	}
	if len(f.Classes) > 0 && !slices.ContainsFunc(f.Classes, func(pattern string) bool {
		return c.Class != "" && classPatternMatches(pattern, c.Class)
	}) {
		return false
	}
	return len(f.Severities) == 0 || slices.Contains(f.Severities, c.Severity)
}
