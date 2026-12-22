package eval

import (
	"maps"
	"slices"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
)

// Uses returns what the checks of a library ask of each surface, computed from the checks: the pack format, the
// facts that are read and the actions that fixes and their rollbacks call. The surfaces and the items of each are
// sorted, with no repeat, and a surface that nothing uses is left out. A check that Compile left out of the
// library asks nothing. An item that names a fact holds text of the pack.
func Uses(lib *Library) []check.Use {
	format, facts, actions := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, c := range lib.checks {
		c.formatUses(format)
		for _, fact := range c.facts {
			facts["fact:"+fact.Name] = true
		}
		for i := range c.data.Fixes {
			fix := &c.data.Fixes[i]
			actionUse(actions, fix.Action)
			if fix.Rollback != nil {
				actionUse(actions, fix.Rollback.Action)
			}
		}
	}
	var out []check.Use
	// In the order of the ids of the surfaces.
	for _, use := range [...]struct {
		surface string
		items   map[string]bool
	}{
		{check.SurfaceAction, actions},
		{check.SurfaceCheckFacts, facts},
		{check.SurfaceCheckPack, format},
	} {
		if len(use.items) > 0 {
			out = append(out, check.Use{Surface: use.surface, Items: slices.Sorted(maps.Keys(use.items))})
		}
	}
	return out
}

// formatUses adds the items of the pack format that the check uses.
func (c *Check) formatUses(items map[string]bool) {
	items["schema:"+check.PackSchema] = true
	for _, binding := range c.data.Bind {
		items["binding:"+bindingKind(binding)] = true
	}
	for name, used := range map[string]bool{
		"need:body":        c.needsBody,
		"feature:clock":    c.step > 0,
		"feature:each":     c.data.Each != nil,
		"feature:explains": len(c.data.Explains) > 0,
		"feature:same-as":  len(c.data.SameAs) > 0,
	} {
		if used {
			items[name] = true
		}
	}
}

// bindingKind is the name in a pack of the one kind that a binding declares.
func bindingKind(binding check.Binding) string {
	switch {
	case binding.Related != nil:
		return "related"
	case binding.History != nil:
		return "history"
	case binding.Metric != nil:
		return "metric"
	case binding.Events != nil:
		return "events"
	case binding.Findings != nil:
		return "findings"
	}
	return "detector"
}

// actionUse adds the action that a fix calls, if it calls one. The id of an action of the host names the host
// already.
func actionUse(items map[string]bool, action *check.ActionRef) {
	if action == nil {
		return
	}
	id := strings.TrimPrefix(action.ID, action.Plugin+"/")
	items["action:"+action.Plugin+"/"+id] = true
}
