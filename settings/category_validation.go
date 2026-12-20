package settings

import (
	"errors"
	"fmt"
	"slices"
)

// maxGroupDepth is the deepest allowed Group nesting (a root group is depth 1).
const maxGroupDepth = 2

// ErrInvalidCategory reports a Category whose groups, parents or conditions are inconsistent.
var ErrInvalidCategory = errors.New("invalid settings category")

// ValidateCategory checks one page in isolation: group IDs are unique and nest at
// most two deep without cycles, every Setting.Group names a declared group, and
// every Condition names a sibling setting.
func ValidateCategory(c *Category) error {
	var errs []error
	fail := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf("category %q: "+format, append([]any{c.ID}, args...)...))
	}

	groups := make(map[string]*Group, len(c.Groups))
	for i := range c.Groups {
		g := &c.Groups[i]
		switch {
		case g.ID == "":
			fail("group at index %d has no id", i)
		case groups[g.ID] != nil:
			fail("duplicate group %q", g.ID)
		default:
			groups[g.ID] = g
		}
	}
	for i := range c.Groups {
		g := &c.Groups[i]
		if g.ID == "" || groups[g.ID] != g {
			continue
		}
		if g.Parent != "" && groups[g.Parent] == nil {
			fail("group %q has unknown parent %q", g.ID, g.Parent)
			continue
		}
		depth, cyclic := groupDepth(groups, g)
		if cyclic {
			fail("group %q is part of a parent cycle", g.ID)
		} else if depth > maxGroupDepth {
			fail("group %q is nested %d deep (max %d)", g.ID, depth, maxGroupDepth)
		}
		errs = append(errs, validateCondition(c, "group "+g.ID, g.VisibleWhen)...)
	}

	for _, id := range sortedSettingIDs(c.Settings) {
		s := c.Settings[id]
		if s.ID != id {
			fail("setting keyed %q has id %q", id, s.ID)
		}
		if s.Group != "" && groups[s.Group] == nil {
			fail("setting %q names unknown group %q", id, s.Group)
		}
		errs = append(errs, validateCondition(c, "setting "+id+" visibleWhen", s.VisibleWhen)...)
		errs = append(errs, validateCondition(c, "setting "+id+" enabledWhen", s.EnabledWhen)...)
	}
	return wrapInvalid(errs)
}

// ValidateCategories checks every page and the page tree: IDs are unique, each
// Parent names another page, parents form no cycle, and setting IDs are unique across pages.
func ValidateCategories(cats []Category) error {
	byID, errs := indexCategories(cats)
	owner := map[string]string{}
	for i := range cats {
		c := &cats[i]
		if c.ID == "" || byID[c.ID] != c {
			continue
		}
		for _, id := range sortedSettingIDs(c.Settings) {
			if first, dup := owner[id]; dup {
				errs = append(errs, fmt.Errorf("setting %q is declared on categories %q and %q", id, first, c.ID))
			}
			owner[id] = c.ID
		}
		if err := ValidateCategory(c); err != nil {
			errs = append(errs, err)
		}
		if c.Parent == "" {
			continue
		}
		if byID[c.Parent] == nil {
			errs = append(errs, fmt.Errorf("category %q has unknown parent %q", c.ID, c.Parent))
			continue
		}
		if hasParentCycle(byID, c) {
			errs = append(errs, fmt.Errorf("category %q is part of a parent cycle", c.ID))
		}
	}
	return wrapInvalid(errs)
}

// indexCategories maps each valid, first-seen category by ID and reports blank and duplicate IDs.
func indexCategories(cats []Category) (map[string]*Category, []error) {
	var errs []error
	byID := make(map[string]*Category, len(cats))
	for i := range cats {
		c := &cats[i]
		if c.ID == "" {
			errs = append(errs, fmt.Errorf("category at index %d has no id", i))
			continue
		}
		if byID[c.ID] != nil {
			errs = append(errs, fmt.Errorf("duplicate category %q", c.ID))
			continue
		}
		byID[c.ID] = c
	}
	return byID, errs
}

// hasParentCycle reports whether walking up from c revisits a category.
func hasParentCycle(byID map[string]*Category, c *Category) bool {
	seen := map[string]bool{}
	for cur := c; cur != nil && cur.Parent != ""; cur = byID[cur.Parent] {
		if seen[cur.ID] {
			return true
		}
		seen[cur.ID] = true
	}
	return false
}

func wrapInvalid(errs []error) error {
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrInvalidCategory, errors.Join(errs...))
}

// groupDepth returns the nesting depth of g (1 for a root) and whether its parent chain loops.
func groupDepth(groups map[string]*Group, g *Group) (int, bool) {
	depth := 1
	for cur := g; cur.Parent != ""; depth++ {
		next := groups[cur.Parent]
		if next == nil {
			return depth, false
		}
		if next == g || depth > len(groups) {
			return depth, true
		}
		cur = next
	}
	return depth, false
}

func validateCondition(c *Category, where string, cond *Condition) []error {
	if cond == nil {
		return nil
	}
	var errs []error
	if cond.Setting == "" && len(cond.All) == 0 && len(cond.Any) == 0 {
		errs = append(errs, fmt.Errorf("category %q: %s: condition names no setting", c.ID, where))
	}
	if cond.Setting != "" {
		if _, ok := c.Settings[cond.Setting]; !ok {
			errs = append(errs, fmt.Errorf(
				"category %q: %s: condition names unknown sibling setting %q", c.ID, where, cond.Setting))
		}
	}
	for i := range cond.All {
		errs = append(errs, validateCondition(c, where, &cond.All[i])...)
	}
	for i := range cond.Any {
		errs = append(errs, validateCondition(c, where, &cond.Any[i])...)
	}
	return errs
}

func sortedSettingIDs(m map[string]Setting) []string {
	ids := make([]string, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}
