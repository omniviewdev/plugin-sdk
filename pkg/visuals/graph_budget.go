package visuals

import (
	"encoding/json"
	"maps"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/typeselect"
)

// A type's style carries every relation and lens of its plugin and each hint
// whose target matches it. The style of every type a wildcard hint matches
// repeats it, in each snapshot and delta of the window's visuals, so what one
// style carries is capped.
const (
	maxGraphViewDeclarations = maxGraphRelations + maxGraphLenses + 32
	maxGraphViewBytes        = 32 << 10
)

// GraphBudget enforces the limits shared by one plugin's packs. Its zero value
// starts a new plugin. Chip fact names, unlike presets, are budgeted per pack.
type GraphBudget struct {
	relations map[string]bool
	lenses    map[string]bool
	types     int
	targets   map[Target]graphTargetBudget
	view      graphCost
	exact     map[Target]graphCost
}

type graphTargetBudget struct {
	chips   int
	grouped bool
}

// Add includes one parsed pack. An absent section or a rejected pack leaves
// the budget unchanged, so a failed pack cannot displace a later valid one.
// Every error is a [*GraphHintError].
func (b *GraphBudget) Add(h *GraphHints) error {
	if h == nil {
		return nil
	}
	if err := b.checkCounts(h); err != nil {
		return err
	}
	pending := GraphBudget{
		relations: make(map[string]bool, len(h.Relations)), lenses: make(map[string]bool, len(h.Lenses)),
		types: len(h.Types), targets: make(map[Target]graphTargetBudget),
		view: b.view, exact: make(map[Target]graphCost),
	}
	if err := b.checkNames(h, &pending); err != nil {
		return err
	}
	if err := b.checkTargets(h.Types, pending.targets); err != nil {
		return err
	}
	if err := b.checkView(h, &pending); err != nil {
		return err
	}
	b.keep(&pending)
	return nil
}

func (b *GraphBudget) checkCounts(h *GraphHints) error {
	switch {
	case len(b.relations)+len(h.Relations) > maxGraphRelations:
		return graphErrorf("graph.relations: at most %d relations per plugin", maxGraphRelations)
	case len(b.lenses)+len(h.Lenses) > maxGraphLenses:
		return graphErrorf("graph.lenses: at most %d lenses per plugin", maxGraphLenses)
	case b.types+len(h.Types) > maxGraphTypes:
		return graphErrorf("graph.types: at most %d declarations per plugin", maxGraphTypes)
	}
	return nil
}

// checkNames collects the relation types and lens ids of h into pending; no
// plugin declares one twice.
func (b *GraphBudget) checkNames(h *GraphHints, pending *GraphBudget) error {
	for i := range h.Relations {
		typ := h.Relations[i].Type
		if b.relations[typ] || pending.relations[typ] {
			return graphErrorf("graph.relations[%d]: duplicate relation type", i)
		}
		pending.relations[typ] = true
	}
	for i := range h.Lenses {
		id := h.Lenses[i].ID
		if b.lenses[id] || pending.lenses[id] {
			return graphErrorf("graph.lenses[%d]: duplicate lens id", i)
		}
		pending.lenses[id] = true
	}
	return nil
}

// keep adds what a pack that passed every check used.
func (b *GraphBudget) keep(pending *GraphBudget) {
	if b.relations == nil {
		*b = *pending
		return
	}
	maps.Copy(b.relations, pending.relations)
	maps.Copy(b.lenses, pending.lenses)
	maps.Copy(b.targets, pending.targets)
	maps.Copy(b.exact, pending.exact)
	b.types += pending.types
	b.view = pending.view
}

func (b *GraphBudget) checkTargets(types []GraphTypeHint, pending map[Target]graphTargetBudget) error {
	for i := range types {
		hint := &types[i]
		if len(hint.Chips) == 0 && hint.GroupBy == nil {
			continue
		}
		used, ok := pending[hint.Target]
		if !ok {
			used = b.targets[hint.Target]
		}
		used.chips += len(hint.Chips)
		if used.chips > maxGraphChips {
			return graphErrorf("graph.types[%d]: at most %d chips per type", i, maxGraphChips)
		}
		if used.grouped && hint.GroupBy != nil {
			return graphErrorf("graph.types[%d]: only one groupBy per type", i)
		}
		used.grouped = used.grouped || hint.GroupBy != nil
		pending[hint.Target] = used
	}
	return nil
}

// graphCost is what hints add to one type's style.
type graphCost struct{ declarations, bytes int }

func (c *graphCost) add(declarations int, hints any) {
	if declarations == 0 {
		return
	}
	c.declarations += declarations
	raw, err := json.Marshal(hints)
	if err != nil {
		c.bytes += maxGraphViewBytes + 1 // hints that cannot be sent are over any cap
		return
	}
	c.bytes += len(raw)
}

func (c graphCost) plus(other graphCost) graphCost {
	return graphCost{declarations: c.declarations + other.declarations, bytes: c.bytes + other.bytes}
}

func (c graphCost) over() bool {
	return c.declarations > maxGraphViewDeclarations || c.bytes > maxGraphViewBytes
}

// wildcardTarget reports a pattern that matches more than one type: "*" or
// "<prefix>/*".
func wildcardTarget(pattern string) bool {
	return typeselect.Valid(pattern) && strings.Contains(pattern, "*")
}

// checkView bounds what one type's style carries. Relations, lenses and
// wildcard hints are in the style of every type they match, so they share one
// budget; any other hint is in the style of the one type it names, on top of
// that. Sums that include earlier packs of the plugin are left in pending.
func (b *GraphBudget) checkView(h *GraphHints, pending *GraphBudget) error {
	view := b.view
	view.add(len(h.Relations), h.Relations)
	view.add(len(h.Lenses), h.Lenses)
	for i := range h.Types {
		hint := &h.Types[i]
		if wildcardTarget(hint.Target.Type) {
			view.add(1, hint)
			view.bytes += hint.cut()
			continue
		}
		cost, ok := pending.exact[hint.Target]
		if !ok {
			cost = b.exact[hint.Target]
		}
		cost.add(1, hint)
		cost.bytes += hint.cut()
		pending.exact[hint.Target] = cost
	}
	pending.view = view
	if view.over() {
		return graphErrorf("graph: at most %d declarations and %d bytes of relations, lenses and wildcard type hints "+
			"per plugin, because the style of every type carries them", maxGraphViewDeclarations, maxGraphViewBytes)
	}
	if name, over := pending.firstTypeOver(view); over {
		return graphErrorf("graph.types: at most %d declarations and %d bytes of hints in the style of the type %q",
			maxGraphViewDeclarations, maxGraphViewBytes, echo(name))
	}
	return nil
}

// firstTypeOver is the first name, in sorted order, of a type whose own hints
// take its style over the cap on top of view: a refusal names the same type
// every time.
func (b *GraphBudget) firstTypeOver(view graphCost) (string, bool) {
	first, over := "", false
	for target, cost := range b.exact {
		if view.plus(cost).over() && (!over || target.Type < first) {
			first, over = target.Type, true
		}
	}
	return first, over
}
