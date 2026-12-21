package settings

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func page(id string, mutate func(*Category)) Category {
	c := Category{ID: id, Settings: map[string]Setting{
		"mode": {ID: "mode", Type: Text},
		"x":    {ID: "x", Type: Text},
	}}
	if mutate != nil {
		mutate(&c)
	}
	return c
}

func TestValidateCategory(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*Category)
		wantErr string
	}{
		{name: "valid"},
		{
			name: "valid nested group and condition",
			mutate: func(c *Category) {
				c.Groups = []Group{{ID: "g"}, {ID: "h", Parent: "g", VisibleWhen: &Condition{Setting: "mode"}}}
				x := c.Settings["x"]
				x.Group = "h"
				x.EnabledWhen = &Condition{All: []Condition{{Setting: "mode", Equals: "a"}}}
				c.Settings["x"] = x
			},
		},
		{
			name: "unknown setting group",
			mutate: func(c *Category) {
				x := c.Settings["x"]
				x.Group = "missing"
				c.Settings["x"] = x
			},
			wantErr: `unknown group "missing"`,
		},
		{
			name:    "duplicate group",
			mutate:  func(c *Category) { c.Groups = []Group{{ID: "g"}, {ID: "g"}} },
			wantErr: `duplicate group "g"`,
		},
		{
			name:    "unknown group parent",
			mutate:  func(c *Category) { c.Groups = []Group{{ID: "g", Parent: "nope"}} },
			wantErr: `unknown parent "nope"`,
		},
		{
			name: "group nested three deep",
			mutate: func(c *Category) {
				c.Groups = []Group{{ID: "a"}, {ID: "b", Parent: "a"}, {ID: "c", Parent: "b"}}
			},
			wantErr: `group "c" is nested 3 deep`,
		},
		{
			name:    "group cycle",
			mutate:  func(c *Category) { c.Groups = []Group{{ID: "a", Parent: "b"}, {ID: "b", Parent: "a"}} },
			wantErr: "parent cycle",
		},
		{
			name: "condition on non-sibling",
			mutate: func(c *Category) {
				x := c.Settings["x"]
				x.VisibleWhen = &Condition{Setting: "elsewhere", Equals: 1}
				c.Settings["x"] = x
			},
			wantErr: `unknown sibling setting "elsewhere"`,
		},
		{
			name: "nested condition on non-sibling",
			mutate: func(c *Category) {
				x := c.Settings["x"]
				x.EnabledWhen = &Condition{Any: []Condition{{Setting: "mode"}, {Setting: "ghost"}}}
				c.Settings["x"] = x
			},
			wantErr: `"ghost"`,
		},
		{
			name:    "group condition on non-sibling",
			mutate:  func(c *Category) { c.Groups = []Group{{ID: "g", VisibleWhen: &Condition{Setting: "ghost"}}} },
			wantErr: `"ghost"`,
		},
		{
			name: "empty condition",
			mutate: func(c *Category) {
				x := c.Settings["x"]
				x.VisibleWhen = &Condition{}
				c.Settings["x"] = x
			},
			wantErr: "names no setting",
		},
		{
			name:    "key differs from id",
			mutate:  func(c *Category) { c.Settings["y"] = Setting{ID: "other"} },
			wantErr: `keyed "y" has id "other"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := page("p", tc.mutate)
			err := ValidateCategory(&c)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, ErrInvalidCategory)
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

func TestValidateCategories(t *testing.T) {
	root := page("plugin", func(c *Category) { c.Settings = map[string]Setting{"a": {ID: "a"}} })
	child := func(id, parent, setting string) Category {
		return Category{ID: id, Parent: parent, Settings: map[string]Setting{setting: {ID: setting}}}
	}
	require.NoError(t, ValidateCategories([]Category{root, child("c1", "plugin", "b"), child("c2", "c1", "c")}))

	for name, tc := range map[string]struct {
		cats []Category
		want string
	}{
		"unknown parent": {[]Category{root, child("c1", "ghost", "b")}, `unknown parent "ghost"`},
		"self parent":    {[]Category{child("c1", "c1", "b")}, "parent cycle"},
		"cycle":          {[]Category{child("c1", "c2", "b"), child("c2", "c1", "c")}, "parent cycle"},
		"duplicate page": {[]Category{root, child("plugin", "", "b")}, `duplicate category "plugin"`},
		"setting on pages": {
			[]Category{root, child("c1", "plugin", "a")},
			`setting "a" is declared on categories "plugin" and "c1"`,
		},
		"invalid page": {[]Category{{ID: "p", Groups: []Group{{ID: "g", Parent: "x"}}}}, `unknown parent "x"`},
	} {
		t.Run(name, func(t *testing.T) {
			err := ValidateCategories(tc.cats)
			require.ErrorIs(t, err, ErrInvalidCategory)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestNewCategoryAssignsDeclaredOrderOnlyWhenUnset(t *testing.T) {
	c := NewCategory("p", "P",
		Setting{ID: "z", Label: "Z"},
		Setting{ID: "a", Label: "A", Order: 10},
		Setting{ID: "m", Label: "M"},
	)
	var ids []string
	for _, s := range c.OrderedSettings() {
		ids = append(ids, s.ID)
	}
	require.Equal(t, []string{"z", "m", "a"}, ids, "declared order, not label order")
}

func TestOrderedSettingsTiesSortByLabel(t *testing.T) {
	c := Category{Settings: map[string]Setting{
		"1": {ID: "1", Label: "Beta"}, "2": {ID: "2", Label: "Alpha"},
	}}
	got := c.OrderedSettings()
	require.Equal(t, "Alpha", got[0].Label)
}

func TestProviderMergeUpdatesLayoutMetadataAndCloneIsolates(t *testing.T) {
	declare := func(group string, minimum float64) []Category {
		return []Category{{
			ID: "plugin", Order: 1, Groups: []Group{{ID: group, Label: "G"}},
			Settings: map[string]Setting{"x": {ID: "x", Type: Integer, Default: 1, Group: group, Min: &minimum,
				VisibleWhen: &Condition{Setting: "x", In: []any{1}}}},
		}}
	}
	impl, ok := NewProvider(ProviderOpts{PluginSettings: declare("old", 1)}).(*provider)
	require.True(t, ok)
	p := impl
	p.mergeSettings(declare("new", 5)...)

	got := p.ListSettings()["plugin"]
	require.Equal(t, "new", got.Groups[0].ID)
	require.Equal(t, "new", got.Settings["x"].Group)
	require.InDelta(t, 5.0, *got.Settings["x"].Min, 0)

	*got.Settings["x"].Min = 99
	got.Settings["x"].VisibleWhen.In[0] = 42
	got.Groups[0].ID = "mutated"
	again := p.ListSettings()["plugin"]
	require.InDelta(t, 5.0, *again.Settings["x"].Min, 0)
	require.Equal(t, 1, again.Settings["x"].VisibleWhen.In[0])
	require.Equal(t, "new", again.Groups[0].ID)
}
