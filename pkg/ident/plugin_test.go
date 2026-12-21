package ident_test

import (
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/ident"
)

func TestCheckPluginID(t *testing.T) {
	const (
		form = "plugin id must be lower case letters, digits, hyphens and dots, start and end with a " +
			"letter or digit, and have no two dots in a row"
		length     = "plugin id must be at most 63 bytes"
		underscore = "plugin id must not contain an underscore"
		reserved   = "plugin id is reserved for the host"
	)
	tests := []struct {
		name string
		id   string
		want string
	}{
		{"empty", "", form},
		{"one byte", "a", ""},
		{"63 bytes", strings.Repeat("a", 63), ""},
		{"64 bytes", strings.Repeat("a", 64), length},
		{"trailing dot", "acme.", form},
		{"dot dot", "..", form},
		{"device name", "NUL", form},
		{"device name with extension", "com1.acme", form},
		{"slash", "acme/widgets", form},
		{"space", "acme widgets", form},
		{"host id", "omniview", reserved},
		{"host id prefix", "omniview-widgets", ""},
		{"host id with underscore", "omniview_widgets", underscore},
		{"underscore", "acme_widgets", underscore},
		{"leading underscore", "_acme", underscore},
		{"valid", "acme-widgets.v2", ""},
		{"62 bytes", strings.Repeat("a", 62), ""},
		{"capital", "Acme", form},
		{"mixed case host id", "Omniview", form},
		{"upper case host id", "OMNIVIEW", form},
		{"host id with suffix", "omniview-x", ""},
		{"leading hyphen", "-acme", form},
		{"trailing hyphen", "acme-", form},
		{"leading dot", ".acme", form},
		{"double dot", "a..b", form},
		{"only hyphens", "---", form},
		{"dot and hyphen", ".-", form},
		{"single letter", "a", ""},
		{"hyphen inside", "a-b", ""},
		{"dot inside", "a.b", ""},
		{"single digit", "9", ""},
		{"digits and hyphen", "k8s.io-x", ""},
		{"dot then hyphen", "a.-b", ""},
		{"digits", "acme9", ""},
		{"64 bytes with underscore", strings.Repeat("a", 63) + "_", length},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ident.CheckPluginID(tc.id)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("CheckPluginID: unexpected error %q", err)
				}
				return
			}
			if err == nil || err.Error() != tc.want {
				t.Fatalf("CheckPluginID error = %v, want %q", err, tc.want)
			}
			if tc.id != "" && strings.Contains(err.Error(), tc.id) {
				t.Fatalf("error %q holds the id", err)
			}
		})
	}
}

func TestReservedPluginID(t *testing.T) {
	cases := map[string]bool{"omniview": true, "Omniview": false, "omniview_": false, "": false, "acme": false}
	for id, want := range cases {
		if got := ident.ReservedPluginID(id); got != want {
			t.Errorf("ReservedPluginID(%q) = %v, want %v", id, got, want)
		}
	}
}

func TestValidContentName(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want bool
	}{
		{"empty", "", false},
		{"one byte", "a", true},
		{"48 bytes", strings.Repeat("a", 48), true},
		{"49 bytes", strings.Repeat("a", 49), false},
		{"digits and underscores", "plan_2_go", true},
		{"hyphen", "plan-go", false},
		{"capital", "Plan", false},
		{"dot", "plan.go", false},
		{"space", "plan go", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ident.ValidContentName(tc.in); got != tc.want {
				t.Fatalf("ValidContentName(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestValidMCPName(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want bool
	}{
		{"empty", "", false},
		{"one byte", "a", true},
		{"128 bytes", strings.Repeat("a", 128), true},
		{"129 bytes", strings.Repeat("a", 129), false},
		{"every class", "Acme-widgets.v2_Find9", true},
		{"slash", "acme/widgets", false},
		{"space", "acme widgets", false},
		{"colon", "acme:widgets", false},
		{"non ASCII", "acm\u00e9", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ident.ValidMCPName(tc.in); got != tc.want {
				t.Fatalf("ValidMCPName(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

// The longest plugin id and the longest tool id make the longest name that is still an MCP name.
func TestMCPNameLongestPair(t *testing.T) {
	plugin, tool := strings.Repeat("a", ident.MaxPluginIDBytes), strings.Repeat("b", 64)
	if err := ident.CheckPluginID(plugin); err != nil || !ident.ValidToolID(tool) {
		t.Fatalf("setup: plugin %v, tool %v", err, ident.ValidToolID(tool))
	}
	name := ident.MCPName(plugin, tool)
	if len(name) != 128 || !ident.ValidMCPName(name) {
		t.Fatalf("name has %d bytes, valid %v", len(name), ident.ValidMCPName(name))
	}
}

func TestMCPNameHost(t *testing.T) {
	id, err := ident.ParseHostActionID("omniview/graph.find.v1")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ident.MCPName(ident.HostPlugin, "graph_find"), id.MCPName(); got != want {
		t.Fatalf("MCPName = %q, want %q", got, want)
	}
}

// Over a small alphabet that holds the separators, no two valid pairs write one name, and every name is an MCP name.
func TestMCPNameInjective(t *testing.T) {
	plugins := alphabetWords([]string{"a", "b", "A", "0", "_", "-", "."}, 3, func(s string) bool {
		return ident.CheckPluginID(s) == nil
	})
	locals := alphabetWords([]string{"a", "b", "_", "0"}, 3, func(s string) bool {
		return ident.ValidContentName(s) || ident.ValidToolID(s)
	})
	if len(plugins) == 0 || len(locals) == 0 {
		t.Fatalf("no pairs: %d plugins, %d locals", len(plugins), len(locals))
	}
	seen := make(map[string][2]string, len(plugins)*len(locals))
	for _, p := range plugins {
		for _, l := range locals {
			name := ident.MCPName(p, l)
			if !ident.ValidMCPName(name) {
				t.Fatalf("MCPName(%q, %q) = %q is not an MCP name", p, l, name)
			}
			if prev, dup := seen[name]; dup {
				t.Fatalf("pairs %q and %q write the name %q", prev, [2]string{p, l}, name)
			}
			seen[name] = [2]string{p, l}
		}
	}
}

func TestMCPNameAllocations(t *testing.T) {
	plugin, local := "acme-widgets", "find_all"
	var sink string
	if n := testing.AllocsPerRun(100, func() { sink = ident.MCPName(plugin, local) }); n > 1 {
		t.Fatalf("MCPName allocates %v times, want at most 1", n)
	}
	_ = sink
}

// alphabetWords lists every string of 1 to limit symbols that keep accepts.
func alphabetWords(alphabet []string, limit int, keep func(string) bool) []string {
	var out []string
	level := []string{""}
	for range limit {
		var next []string
		for _, prefix := range level {
			for _, s := range alphabet {
				next = append(next, prefix+s)
			}
		}
		for _, w := range next {
			if keep(w) {
				out = append(out, w)
			}
		}
		level = next
	}
	return out
}

// The candidates hold underscores, capitals and digits before the filter, so a rule that stops refusing one is caught.
func TestCheckPluginIDRefusesWhatMCPNameCannotCarry(t *testing.T) {
	for _, id := range alphabetWords([]string{"a", "A", "0", "_", "-", "."}, 3, func(string) bool { return true }) {
		err := ident.CheckPluginID(id)
		if strings.ContainsAny(id, "_ABCDEFGHIJKLMNOPQRSTUVWXYZ") && err == nil {
			t.Fatalf("CheckPluginID accepted %q", id)
		}
	}
}
