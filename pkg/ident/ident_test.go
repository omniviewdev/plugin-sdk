package ident_test

import (
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/ident"
)

const (
	// longestMCPName is the longest name that the tool id rule allows. The name omniview_<area>_<verb> spends ten
	// bytes on the plugin id and the two underscores, so an area and a verb hold 54 bytes between them.
	longestMCPName = 64
	longestWords   = longestMCPName - len("omniview__")
)

// hostRow is a host id that the parse takes: its text, the parts the parse must find in it, and its MCP name.
type hostRow struct {
	text, area, verb string
	major            int
	mcp              string
}

func acceptedHostIDs() []hostRow {
	return []hostRow{
		{"omniview/graph.action_runs.v1", "graph", "action_runs", 1, "omniview_graph_action_runs"},
		{"omniview/graph.neighbourhood.v1", "graph", "neighbourhood", 1, "omniview_graph_neighbourhood"},
		{"omniview/dev.plugins.v1", "dev", "plugins", 1, "omniview_dev_plugins"},
		{"omniview/dev.problems.v12", "dev", "problems", 12, "omniview_dev_problems"},
		{"omniview/a.b.v1", "a", "b", 1, "omniview_a_b"},
		{"omniview/a1.b2_c3.v9", "a1", "b2_c3", 9, "omniview_a1_b2_c3"},
		{"omniview/graph_.find__.v1", "graph_", "find__", 1, "omniview_graph__find__"},
		{"omniview/graph.find.v10", "graph", "find", 10, "omniview_graph_find"},
		{"omniview/graph.find.v2147483647", "graph", "find", 2147483647, "omniview_graph_find"},
	}
}

// refusedHostID is text that the parse refuses, with a name for the reason.
type refusedHostID struct {
	name, text string
}

func refusedHostIDs() []refusedHostID {
	return []refusedHostID{
		{"an upper case letter in the verb", "omniview/graph.actionRuns.v1"},
		{"an upper case letter in the area", "omniview/Graph.find.v1"},
		{"the old host prefix", "@host/delete"},
		{"another plugin", "acme/graph.find.v1"},
		{"the plugin id in another case", "Omniview/graph.find.v1"},
		{"a dot after the plugin id", "omniview.graph.find.v1"},
		{"an MCP name", "omniview_graph_find"},
		{"a tool id", "graph_find"},
		{"empty", ""},
		{"the plugin id alone", "omniview"},
		{"the plugin id and a slash", "omniview/"},
		{"an area only", "omniview/graph"},
		{"no major", "omniview/graph.find"},
		{"no verb", "omniview/graph.v1"},
		{"an empty area", "omniview/.find.v1"},
		{"an empty verb", "omniview/graph..v1"},
		{"a part too many", "omniview/graph.find.extra.v1"},
		{"text after the major", "omniview/graph.find.v1.0"},
		{"a slash after the major", "omniview/graph.find.v1/"},
		{"a leading space", " omniview/graph.find.v1"},
		{"a trailing space", "omniview/graph.find.v1 "},
		{"a trailing newline", "omniview/graph.find.v1\n"},
		{"a NUL byte", "omniview/graph.find.v1\x00"},
		{"a digit first in the area", "omniview/1graph.find.v1"},
		{"an underscore first in the verb", "omniview/graph._find.v1"},
		{"a hyphen in the verb", "omniview/graph.find-all.v1"},
		{"a space in the area", "omniview/gr aph.find.v1"},
		{"a letter beyond ASCII", "omniview/graph.f\u00efnd.v1"},
		{"a major of zero", "omniview/graph.find.v0"},
		{"a leading zero in the major", "omniview/graph.find.v01"},
		{"two zeros as the major", "omniview/graph.find.v00"},
		{"no digits in the major", "omniview/graph.find.v"},
		{"no letter before the major", "omniview/graph.find.1"},
		{"a capital V", "omniview/graph.find.V1"},
		{"a negative major", "omniview/graph.find.v-1"},
		{"a signed major", "omniview/graph.find.v+1"},
		{"a major beyond 31 bits", "omniview/graph.find.v2147483648"},
		{"a major of eleven digits", "omniview/graph.find.v10000000000"},
		{"a major of forty digits", "omniview/graph.find.v" + strings.Repeat("9", 40)},
		{"an MCP name of 65 bytes", words(longestWords/2, longestWords/2+1)},
	}
}

// words writes the host id v1 whose area has areaLen bytes and whose verb has verbLen bytes.
func words(areaLen, verbLen int) string {
	return "omniview/" + strings.Repeat("a", areaLen) + "." + strings.Repeat("b", verbLen) + ".v1"
}

func TestParseHostActionIDTakesAHostID(t *testing.T) {
	for _, row := range acceptedHostIDs() {
		t.Run(row.text, func(t *testing.T) {
			id, err := ident.ParseHostActionID(row.text)
			require.NoError(t, err)
			assert.Equal(t, ident.HostActionID{Area: row.area, Verb: row.verb, Major: row.major}, id)
		})
	}
}

func TestParseHostActionIDRefusesWhatIsNoHostID(t *testing.T) {
	for _, row := range refusedHostIDs() {
		t.Run(row.name, func(t *testing.T) {
			id, err := ident.ParseHostActionID(row.text)
			require.Error(t, err)
			assert.Zero(t, id)
		})
	}
}

func TestAnIDWritesBackWhatItWasParsedFrom(t *testing.T) {
	for _, row := range acceptedHostIDs() {
		id, err := ident.ParseHostActionID(row.text)
		require.NoError(t, err)
		assert.Equal(t, row.text, id.String())

		again, err := ident.ParseHostActionID(id.String())
		require.NoError(t, err)
		assert.Equal(t, id, again)
	}
}

func TestTheMCPNameLeavesOutTheMajor(t *testing.T) {
	for _, row := range acceptedHostIDs() {
		id, err := ident.ParseHostActionID(row.text)
		require.NoError(t, err)
		assert.Equal(t, row.mcp, id.MCPName())
		assert.True(t, ident.ValidToolID(id.MCPName()), "the MCP name of %q is no tool id", row.text)
	}

	first, err := ident.ParseHostActionID("omniview/graph.find.v1")
	require.NoError(t, err)
	second, err := ident.ParseHostActionID("omniview/graph.find.v2")
	require.NoError(t, err)
	assert.Equal(t, first.MCPName(), second.MCPName())
	assert.NotEqual(t, first.String(), second.String())
}

func TestTheMCPNameStaysWithinTheToolIDRule(t *testing.T) {
	cases := []struct {
		name              string
		areaLen, verbLen  int
		wantMCPNameLength int // zero when the parse refuses the id
	}{
		{"an even split", longestWords / 2, longestWords / 2, longestMCPName},
		{"a one byte area", 1, longestWords - 1, longestMCPName},
		{"a one byte verb", longestWords - 1, 1, longestMCPName},
		{"an even split, one byte over", longestWords / 2, longestWords/2 + 1, 0},
		{"a one byte area, one byte over", 1, longestWords, 0},
		{"a one byte verb, one byte over", longestWords, 1, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id, err := ident.ParseHostActionID(words(tc.areaLen, tc.verbLen))
			if tc.wantMCPNameLength == 0 {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Len(t, id.MCPName(), tc.wantMCPNameLength)
			assert.True(t, ident.ValidToolID(id.MCPName()))
		})
	}
}

func TestARefusedIDIsNotInItsError(t *testing.T) {
	const canary = "canary-7f3a"
	for _, text := range []string{
		canary + "/graph.find.v1",
		"omniview/" + canary + ".find.v1",
		"omniview/graph." + canary + ".v1",
		"omniview/graph.find.v" + canary,
		"omniview/graph.find.v1." + canary,
	} {
		_, err := ident.ParseHostActionID(text)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), canary)
	}
}

func TestValidToolID(t *testing.T) {
	cases := []struct {
		name string
		id   string
		want bool
	}{
		{"one letter", "a", true},
		{"one digit", "0", true},
		{"one underscore", "_", true},
		{"letters, digits and underscores", "list_items_2", true},
		{"the MCP name of a host tool", "omniview_graph_find", true},
		{"the longest id", strings.Repeat("a", longestMCPName), true},
		{"one byte too long", strings.Repeat("a", longestMCPName+1), false},
		{"empty", "", false},
		{"an upper case letter", "listItems", false},
		{"a hyphen", "list-items", false},
		{"a dot", "list.items", false},
		{"a slash", "list/items", false},
		{"a space", "list items", false},
		{"a leading space", " list", false},
		{"a trailing newline", "list\n", false},
		{"a NUL byte", "list\x00", false},
		{"a letter beyond ASCII", "l\u00efst", false},
		{"a host id", "omniview/graph.find.v1", false},
		{"the old host id", "@host/delete", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, ident.ValidToolID(tc.id))
		})
	}
}

// TestValidToolIDIsTheToolIDPattern checks the rule against the pattern that states it, on every text of up to three
// characters taken from an alphabet of the edge cases, and on the lengths around the bound.
func TestValidToolIDIsTheToolIDPattern(t *testing.T) {
	pattern := regexp.MustCompile(ident.ToolIDPattern)
	check := func(s string) {
		t.Helper()
		assert.Equal(t, pattern.MatchString(s), ident.ValidToolID(s), "the rule and the pattern disagree on %q", s)
	}
	alphabet := []string{"a", "z", "0", "9", "_", "A", "Z", "-", ".", "/", "@", " ", "\n", "\x00", "\u00e9"}
	var grow func(prefix string, left int)
	grow = func(prefix string, left int) {
		if left == 0 {
			return
		}
		for _, next := range alphabet {
			check(prefix + next)
			grow(prefix+next, left-1)
		}
	}
	check("")
	grow("", 3)
	for n := longestMCPName - 1; n <= longestMCPName+2; n++ {
		check(strings.Repeat("a", n))
		check(strings.Repeat("a", n-1) + "-")
	}
}

// hostIDOracle is the host id form written the long way, to check the parse against.
var hostIDOracle = regexp.MustCompile(`^omniview/([a-z][a-z0-9_]*)\.([a-z][a-z0-9_]*)\.v([1-9][0-9]*)$`)

func oracle(s string) (ident.HostActionID, bool) {
	m := hostIDOracle.FindStringSubmatch(s)
	if m == nil {
		return ident.HostActionID{}, false
	}
	major, err := strconv.ParseInt(m[3], 10, 32)
	if err != nil || len("omniview_"+m[1]+"_"+m[2]) > longestMCPName {
		return ident.HostActionID{}, false
	}
	return ident.HostActionID{Area: m[1], Verb: m[2], Major: int(major)}, true
}

// FuzzParseHostActionID checks that the parse takes the texts of the form and no others, that a parsed id writes back
// to its input, and that its MCP name is always a tool id. The seeds run with the ordinary tests.
func FuzzParseHostActionID(f *testing.F) {
	for _, row := range acceptedHostIDs() {
		f.Add(row.text)
	}
	for _, row := range refusedHostIDs() {
		f.Add(row.text)
	}
	f.Fuzz(func(t *testing.T, s string) {
		id, err := ident.ParseHostActionID(s)
		want, wantOK := oracle(s)
		if (err == nil) != wantOK {
			t.Fatalf("%q: the parse gave the error %v, and the form says it is an id: %t", s, err, wantOK)
		}
		if err != nil {
			assert.Zero(t, id)
			return
		}
		assert.Equal(t, want, id)
		assert.Equal(t, s, id.String())
		assert.True(t, ident.ValidToolID(id.MCPName()), "the MCP name of %q is no tool id", s)
	})
}
