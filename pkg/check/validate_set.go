package check

import (
	"cmp"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// maxSetWork is the most steps that the analysis of the links of a set takes: the targets that its links of cause reach
// and the checks that its findings bindings are compared with. A set of at most 16 packs of 128 checks cannot reach it
// with links that mean something, and one that does is refused with a sentence. It counts steps, never time.
const maxSetWork = 1 << 20

// entry is one check of the set.
type entry struct {
	check *Check
	// label is what an issue of the check calls it: its id when the id is well formed, and its position otherwise. The
	// position is the one thing about a check that the pack did not choose.
	label string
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
			if c.Class != "" {
				s.byClass = append(s.byClass, len(s.entries))
			}
			s.entries = append(s.entries, entry{check: c, label: label})
		}
	}
	slices.SortStableFunc(s.byClass, func(a, b int) int {
		return cmp.Compare(s.entries[a].check.Class, s.entries[b].check.Class)
	})
	return s
}

// classOf is the class of the check that byClass holds at i.
func (s *setIndex) classOf(i int) string { return s.entries[s.byClass[i]].check.Class }

// matching returns the positions of the checks whose class the pattern names: the class itself, or every class that
// begins with the prefix of a pattern that ends in .*. The slice is a part of the index and the caller must not change
// it. The classes of a prefix and of an exact class sit together in the order of byClass, since no class holds a slash.
func (s *setIndex) matching(pattern string) []int {
	lower, upper := pattern, pattern+"\x00"
	if prefix, glob := strings.CutSuffix(pattern, classGlob); glob {
		lower, upper = prefix+".", prefix+"/"
	}
	from := sort.Search(len(s.byClass), func(i int) bool { return s.classOf(i) >= lower })
	to := sort.Search(len(s.byClass), func(i int) bool { return s.classOf(i) >= upper })
	return s.byClass[from:to]
}

// analyze finds the links of cause that are part of a cycle and the findings bindings that break the rule of levels. It
// returns false when the set needs more steps than maxSetWork.
func (s *setIndex) analyze() bool {
	budget := maxSetWork
	return s.findCycles(&budget) && s.findLevels(&budget)
}

// targets holds, for each link of cause of each check, the checks that the link reaches.
type targets map[linkKey][]int

// findCycles marks every link of cause that is part of a cycle of causes, one where a check is the cause of a
// finding that, by other links, causes a finding of the first. A link from a check to its own class is one.
func (s *setIndex) findCycles(budget *int) bool {
	reached := make(targets)
	for at := range s.entries {
		explains := s.entries[at].check.Explains
		for i := range explains[:min(len(explains), MaxExplains)] {
			class := explains[i].Class
			if len(class) > MaxClassBytes || !isClassPattern(class) {
				continue
			}
			found := s.matching(class)
			if *budget -= len(found); *budget < 0 {
				return false
			}
			reached[linkKey{at: at, explain: i}] = found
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
	return true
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

// findLevels marks every findings binding that can read the findings of a check that has a findings binding itself.
// Findings are read one level deep: a finding that is made from findings is not an input of another.
func (s *setIndex) findLevels(budget *int) bool {
	var readers []int
	for at := range s.entries {
		if hasFindings(s.entries[at].check.Bind) {
			readers = append(readers, at)
		}
	}
	for _, at := range readers {
		bind := s.entries[at].check.Bind
		for _, name := range slices.Sorted(maps.Keys(bind)) {
			f := bind[name].Findings
			if f == nil {
				continue
			}
			for _, other := range readers {
				if *budget--; *budget < 0 {
					return false
				}
				if f.matches(s.entries[other].check) {
					s.leveled[levelKey{at: at, binding: name}] = true
					break
				}
			}
		}
	}
	return true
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
