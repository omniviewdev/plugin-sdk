package linktest

import (
	"maps"
	"slices"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/link"
)

// Evaluate reads a scenario using the rules in force. It is the reference for [Run]. A neighbourhood joins
// only visible resources, with any permitted out-of-reach evidence separate. A window reads actual key changes
// in the union of its two endpoint neighbourhoods; changes of rank under a cap are not key changes.
func Evaluate(t testing.TB, c Case, s Scenario, e Expectation) Result {
	t.Helper()
	if _, err := c.Table(); err != nil {
		t.Fatalf("the kinds of %q are not valid: %v", c.Name, err)
	}
	var w world
	w.sensitive, w.maxNodes = c.Sensitive, e.MaxNodes
	for i := range c.Rules {
		rule := &c.Rules[i]
		if e.Mode == ModeAll || rule.Strength == link.Strong {
			w.rules = append(w.rules, rule)
		}
	}
	for i := range s.Resources {
		r := &s.Resources[i]
		if r.Outside && (!e.Beyond || e.Window != nil) {
			continue
		}
		if r.ID == e.Root && !r.Outside {
			w.root = r
		}
		w.resources = append(w.resources, r)
	}
	if e.Root != "" && w.root == nil {
		return Result{}
	}
	slices.SortFunc(w.resources, compareRefs)
	cuts := omissions{}
	var result Result
	if e.Window == nil {
		p := w.snapshot(e.At, cuts)
		result = p.result
		for edge := range p.edges {
			result.Links = append(result.Links, edge.link(w.sensitive))
		}
		slices.SortFunc(result.Links, compareLinks)
	} else {
		result.Changes = w.changes(*e.Window, cuts)
	}
	for _, name := range slices.Sorted(maps.Keys(cuts)) {
		result.Cuts = append(result.Cuts, Cut{Rule: name, Count: len(cuts[name]), Cause: CauseFanOut})
	}
	return result
}

// A world is ordered once, before indexing any of its ticks. Resource pointers identify the same ends across ticks.
type world struct {
	resources []*Resource
	rules     []*Rule
	root      *Resource
	maxNodes  int
	sensitive []string
}

type activeKeys struct {
	held map[string][]string
	refs []link.Key
}

func keysAt(r *Resource, tick int) (activeKeys, int) {
	var keys activeKeys
	count := 0
	for _, k := range r.Keys {
		if !k.Active(tick) {
			continue
		}
		if k.Refers() {
			keys.refs = append(keys.refs, k.Key)
		} else {
			if keys.held == nil {
				keys.held = make(map[string][]string)
			}
			keys.held[k.Kind] = append(keys.held[k.Kind], k.Value)
		}
		count++
		if count == link.MaxKeysPerResource {
			break
		}
	}
	for kind, values := range keys.held {
		slices.Sort(values)
		keys.held[kind] = slices.Compact(values)
	}
	return keys, count
}

// Evidence is kept by value until the read is projected. This makes an edge comparable even for a pair rule.
type evidence struct {
	value string
	with  string
}

type edge struct {
	rule     *Rule
	from, to *Resource
	via      evidence
	conflict bool
}

func (e edge) link(sensitive []string) Link {
	r := e.rule
	l := Link{
		From: e.from.ID, To: e.to.ID, Relationship: r.Relationship, Sense: r.Sense, Conflict: e.conflict,
		Via: Via{Kind: r.Kind, Rule: r.Name, Strength: r.Strength, Value: e.via.value, With: nil, Withheld: false},
	}
	if slices.Contains(sensitive, r.Kind) || r.With != "" && slices.Contains(sensitive, r.With) {
		l.Via.Value, l.Via.Withheld = "", true
	} else if r.Join == RulePair {
		l.Via.With = &link.Key{Kind: r.With, Value: e.via.with, Relationship: ""}
	}
	return l
}

type omissions map[string]map[*Resource]bool

func (o omissions) omit(rule *Rule, r *Resource) {
	if o[rule.Name] == nil {
		o[rule.Name] = make(map[*Resource]bool)
	}
	o[rule.Name][r] = true
}

type point struct {
	*world
	keys   map[*Resource]activeKeys
	edges  map[edge]bool
	cuts   omissions
	result Result
}

// A nil cuts means the window has already selected its scope. Within it, read the keys without another cap.
func (w *world) snapshot(tick int, cuts omissions) *point {
	p := &point{
		world: w, keys: make(map[*Resource]activeKeys, len(w.resources)),
		edges: make(map[edge]bool), cuts: cuts, result: Result{},
	}
	for _, r := range w.resources {
		keys, count := keysAt(r, tick)
		p.keys[r] = keys
		if !r.Outside && cuts != nil {
			p.result.Carried = append(p.result.Carried, Carried{Resource: r.ID, Keys: count})
		}
	}
	for _, rule := range w.rules {
		index := p.index(rule)
		if rule.Join == RuleReference {
			p.references(rule, index)
		} else {
			p.peers(rule, index)
		}
	}
	if cuts != nil && w.root != nil && w.maxNodes > 0 {
		p.limitNodes()
	}
	return p
}

// Each bucket is in reference order. Hidden holders only supply the five fields that Beyond allows.
type bucket struct {
	visible []*Resource
	beyond  map[BeyondLink]bool
	counted bool
	except  *Resource
}

func beyondLink(rule *Rule, far *Resource) BeyondLink {
	return BeyondLink{
		Kind: rule.Kind, Rule: rule.Name, Strength: rule.Strength, Environment: far.Environment, Type: far.Type,
	}
}

// Held values are sorted, so a pair's first common evidence is the least shared value of each kind.
func (k activeKeys) evidence(rule *Rule, visit func(evidence)) {
	for _, first := range k.held[rule.Kind] {
		if rule.Join != RulePair {
			visit(evidence{value: first, with: ""})
			continue
		}
		for _, second := range k.held[rule.With] {
			visit(evidence{value: first, with: second})
		}
	}
}

func (p *point) index(rule *Rule) map[evidence]*bucket {
	index := make(map[evidence]*bucket)
	for _, r := range p.resources {
		p.keys[r].evidence(rule, func(key evidence) {
			b := index[key]
			if b == nil {
				b = &bucket{}
				index[key] = b
			}
			if r.Outside {
				if b.beyond == nil {
					b.beyond = make(map[BeyondLink]bool)
				}
				b.beyond[beyondLink(rule, r)] = true
			} else {
				b.visible = append(b.visible, r)
			}
		})
	}
	return index
}

// Leave one extra slot for a possible self match. Every later end is always omitted, except self. Count that
// suffix just once for all visits to this bucket, remembering a skipped self until a different resource visits.
func (b *bucket) candidates(near *Resource, rule *Rule, cuts omissions) []*Resource {
	const prefix = MaxLinksPerReference + 1
	if cuts == nil || len(b.visible) <= prefix {
		return b.visible
	}
	if !b.counted {
		for _, far := range b.visible[prefix:] {
			if far == near {
				b.except = near
			} else {
				cuts.omit(rule, far)
			}
		}
		b.counted = true
	} else if b.except != nil && b.except != near {
		cuts.omit(rule, b.except)
		b.except = nil
	}
	return b.visible[:prefix]
}

func (p *point) beyond(near *Resource, b BeyondLink) {
	if p.result.BeyondLinks == nil {
		p.result.BeyondLinks = make(map[string][]BeyondLink)
	}
	list := p.result.BeyondLinks[near.ID]
	if !slices.Contains(list, b) {
		p.result.BeyondLinks[near.ID] = append(list, b)
	}
}

func (p *point) add(rule *Rule, a, b *Resource, via evidence) {
	if rule.Sense == SenseInverse || rule.Sense == SenseSymmetric && compareRefs(a, b) > 0 {
		a, b = b, a
	}
	conflict := false
	for _, kind := range rule.Agree {
		left, right := p.keys[a].held[kind], p.keys[b].held[kind]
		if len(left) != 0 && len(right) != 0 && !slices.ContainsFunc(left, func(v string) bool {
			_, ok := slices.BinarySearch(right, v)
			return ok
		}) {
			conflict = true
			break
		}
	}
	p.edges[edge{rule: rule, from: a, to: b, via: via, conflict: conflict}] = true
}

// A selection spans one reference, one held value, or all the matching combinations of a pair rule.
type selection struct {
	near    *Resource
	rule    *Rule
	matches map[*Resource]evidence
	beyond  bool
}

func (p *point) collect(s *selection, key evidence, b *bucket) {
	if b == nil {
		return
	}
	for far := range b.beyond {
		p.beyond(s.near, far)
		s.beyond = true
	}
	for _, far := range b.candidates(s.near, s.rule, p.cuts) {
		if far == s.near {
			continue
		}
		if s.matches == nil {
			s.matches = make(map[*Resource]evidence)
		}
		if _, seen := s.matches[far]; !seen {
			s.matches[far] = key
		}
	}
}

func (p *point) join(s selection) {
	if p.cuts == nil || len(s.matches) <= MaxLinksPerReference {
		for far, key := range s.matches {
			p.add(s.rule, s.near, far, key)
		}
		return
	}
	for i, far := range slices.SortedFunc(maps.Keys(s.matches), compareRefs) {
		if i < MaxLinksPerReference {
			p.add(s.rule, s.near, far, s.matches[far])
		} else {
			p.cuts.omit(s.rule, far)
		}
	}
}

func (p *point) peers(rule *Rule, index map[evidence]*bucket) {
	for _, r := range p.resources {
		if r.Outside || p.root != nil && p.root != r {
			continue
		}
		s := selection{near: r, rule: rule, matches: nil, beyond: false}
		p.keys[r].evidence(rule, func(key evidence) {
			p.collect(&s, key, index[key])
			if rule.Join == RuleHolders {
				p.join(s)
				clear(s.matches)
			}
		})
		if rule.Join == RulePair {
			p.join(s)
		}
	}
}

func (p *point) references(rule *Rule, index map[evidence]*bucket) {
	missing := 0
	for _, r := range p.resources {
		for _, k := range p.keys[r].refs {
			if k.Kind != rule.Kind || k.Relationship != rule.Relationship {
				continue
			}
			key := evidence{value: k.Value, with: ""}
			b := index[key]
			if r.Outside || p.root != nil && p.root != r {
				p.reverse(rule, r, key, b)
				continue
			}
			s := selection{near: r, rule: rule, matches: nil, beyond: false}
			p.collect(&s, key, b)
			p.join(s)
			if len(s.matches) == 0 && !s.beyond {
				missing++
			}
		}
	}
	if missing > 0 {
		p.result.Dangling = append(p.result.Dangling, Dangling{Rule: rule.Name, Count: missing})
	}
}

// The reverse side never caps referrers. It can also expose a hidden referrer under a visible holder.
func (p *point) reverse(rule *Rule, r *Resource, key evidence, b *bucket) {
	if b == nil {
		return
	}
	if p.root == nil {
		for _, far := range b.visible {
			p.beyond(far, beyondLink(rule, r))
		}
		return
	}
	if _, held := slices.BinarySearch(p.keys[p.root].held[rule.Kind], key.value); !held {
		return
	}
	if r.Outside {
		p.beyond(p.root, beyondLink(rule, r))
	} else {
		p.add(rule, r, p.root, key)
	}
}

func (p *point) limitNodes() {
	visible := make(map[*Resource]bool)
	for e := range p.edges {
		visible[e.from], visible[e.to] = true, true
	}
	left := p.maxNodes - 1
	for _, r := range p.resources {
		if r != p.root && visible[r] {
			visible[r] = left > 0
			left--
		}
	}
	maps.DeleteFunc(p.edges, func(e edge, _ bool) bool { return !visible[e.from] || !visible[e.to] })
}

// A window scopes the read at both endpoints. Use the same omissions set for both, then follow actual
// key boundaries in scope, including boundaries outside the window to recover whole intervals.
func (w *world) changes(window Window, cuts omissions) []LinkChange {
	scope := make(map[*Resource]bool)
	for _, tick := range []int{window.From, window.To} {
		for e := range w.snapshot(tick, cuts).edges {
			scope[e.from], scope[e.to] = true, true
		}
	}
	w.resources = slices.DeleteFunc(w.resources, func(r *Resource) bool { return !scope[r] })
	var changes []LinkChange
	pieces := w.pieces()
	if window.Read == Diff {
		pieces = netPieces(pieces, window)
	}
	for _, part := range pieces {
		change := LinkChange{
			Link: part.edge.link(w.sensitive), From: part.from, Until: part.until, Kind: Added, At: part.from,
		}
		if window.From < part.from && part.from <= window.To && (window.Read == Changes || part.active(window.To)) {
			changes = append(changes, change)
		}
		if window.From < part.until && part.until <= window.To && (window.Read == Changes || part.active(window.From)) {
			change.Kind, change.At = Removed, part.until
			changes = append(changes, change)
		}
	}
	slices.SortFunc(changes, compareChanges)
	return changes
}

type piece struct {
	edge  edge
	from  int
	until int
}

func (p piece) active(tick int) bool {
	return p.from <= tick && (p.until == 0 || tick < p.until)
}

func (w *world) pieces() []piece {
	ticks := map[int]bool{0: true}
	for _, r := range w.resources {
		for _, k := range r.Keys {
			ticks[k.From], ticks[k.Until] = true, true
		}
	}
	open := make(map[edge]int)
	var previous *point
	var pieces []piece
	for _, tick := range slices.Sorted(maps.Keys(ticks)) {
		current := w.snapshot(tick, nil)
		for e, start := range open {
			if !current.edges[e] || agreementChanged(e, previous, current) {
				pieces = append(pieces, piece{edge: e, from: start, until: tick})
				delete(open, e)
			}
		}
		for e := range current.edges {
			if _, ok := open[e]; !ok {
				open[e] = tick
			}
		}
		previous = current
	}
	for e, start := range open {
		pieces = append(pieces, piece{edge: e, from: start, until: 0})
	}
	return pieces
}

func agreementChanged(e edge, before, after *point) bool {
	for _, kind := range e.rule.Agree {
		if !slices.Equal(before.keys[e.from].held[kind], after.keys[e.from].held[kind]) ||
			!slices.Equal(before.keys[e.to].held[kind], after.keys[e.to].held[kind]) {
			return true
		}
	}
	return false
}

// Diff compares the evidence and conflict at the two endpoints, not the bounds of their pieces.
func netPieces(pieces []piece, window Window) []piece {
	first, last := make(map[edge]bool), make(map[edge]bool)
	for _, p := range pieces {
		if p.active(window.From) {
			first[p.edge] = true
		}
		if p.active(window.To) {
			last[p.edge] = true
		}
	}
	return slices.DeleteFunc(pieces, func(p piece) bool {
		return first[p.edge] == last[p.edge] || !p.active(window.From) && !p.active(window.To)
	})
}
