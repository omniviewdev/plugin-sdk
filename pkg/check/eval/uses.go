package eval

import (
	"maps"
	"slices"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// hostPlugin names the host where a fix calls one of its actions.
const hostPlugin = "omniview"

// Uses returns what the checks of a library ask of each surface, computed from the checks: the pack format, the
// facts that are read and the actions that fixes and their rollbacks call. The surfaces and the items of each are
// sorted, with no repeat, and a surface that nothing uses is left out. A check that Compile left out of the
// library asks nothing. An item that names a fact holds text of the pack.
//
// The items are keys of the facts of a plugin, which bounds what a key may be and how many there are. An item
// that cannot be listed is left out, and an AuthorOnly issue says so: it refuses no check.
func Uses(lib *Library) ([]check.Use, []check.Issue) {
	found := usage{
		format: map[string]bool{}, facts: map[string]bool{}, actions: map[string]bool{},
		issues: nil, room: contract.MaxFactItems, over: false,
	}
	// The checks are in the order of their ids, so the items that fit are the same on every run. The format and
	// the actions are few, and come first: what is left of the bound is the facts'.
	for _, c := range lib.checks {
		c.formatUses(found.format)
	}
	found.room -= len(found.format)
	for _, c := range lib.checks {
		found.calls(c)
	}
	for _, c := range lib.checks {
		found.reads(c)
	}
	if found.over {
		found.report("", "uses", "the checks use more items than the uses of a plugin can list")
	}
	var out []check.Use
	// In the order of the ids of the surfaces.
	for _, use := range [...]struct {
		surface string
		items   map[string]bool
	}{
		{check.SurfaceAction, found.actions},
		{check.SurfaceCheckFacts, found.facts},
		{check.SurfaceCheckPack, found.format},
	} {
		if len(use.items) > 0 {
			out = append(out, check.Use{Surface: use.surface, Items: slices.Sorted(maps.Keys(use.items))})
		}
	}
	return out, found.issues
}

// usage gathers the items of each surface, and the problems of those that cannot be listed.
type usage struct {
	format, facts, actions map[string]bool
	issues                 []check.Issue
	// room is how many more items the facts and the actions may list, and over says that one did not fit.
	room int
	over bool
}

func (u *usage) report(id, field, message string) {
	if len(u.issues) < check.MaxIssues {
		u.issues = append(u.issues, check.Issue{Check: id, Field: field, Message: message, AuthorOnly: true})
	}
}

// reads adds the facts that one check reads.
func (u *usage) reads(c *Check) {
	names := make([]string, 0, len(c.facts)+len(c.explained))
	for _, fact := range c.facts {
		names = append(names, fact.Name)
	}
	names = append(names, c.explained...)
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		u.item(u.facts, c.label, "uses.facts", "fact:"+name)
	}
}

// calls adds the actions that the fixes of one check call.
func (u *usage) calls(c *Check) {
	for i := range c.data.Fixes {
		fix := &c.data.Fixes[i]
		u.action(c.label, fix.Action)
		if fix.Rollback != nil {
			u.action(c.label, fix.Rollback.Action)
		}
	}
}

// action adds the action that a fix calls, if it calls one. The id of an action of the host names the host
// already.
func (u *usage) action(id string, action *check.ActionRef) {
	if action == nil {
		return
	}
	name := action.ID
	if action.Plugin == hostPlugin {
		name = strings.TrimPrefix(name, hostPlugin+"/")
	}
	u.item(u.actions, id, "uses.actions", "action:"+action.Plugin+"/"+name)
}

func (u *usage) item(items map[string]bool, id, field, key string) {
	if !contract.ValidKey(key) {
		u.report(id, field, "a name that the check reads or calls cannot be listed in the uses of a plugin")
		return
	}
	switch {
	case items[key]:
	case u.room <= 0:
		u.over = true
	default:
		items[key] = true
		u.room--
	}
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
