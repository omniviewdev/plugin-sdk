package visuals_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/visuals"
)

const pgoGraphExample = `{
  "relations": [
    { "type": "pgo.replicates", "role": "flow", "first": "source" }
  ],
  "types": [
    { "target": { "provider": "pgo", "type": "pgo::v1::PostgresCluster" }, "tier": 0 },
    { "target": { "provider": "kubernetes", "type": "core::v1::Pod" },
      "when": [{ "field": "pgo.cluster", "op": "present" }],
      "tier": 2,
      "groupBy": { "fact": "pgo.role" },
      "chips": [
        { "fact": "pgo.role" },
        { "fact": "pgo.lagMs", "format": "duration", "attentionAbove": 1000 }
      ] },
    { "target": { "provider": "kubernetes", "type": "batch::v1::Job" },
      "when": [{ "field": "pgo.cluster", "op": "present" }],
      "tier": 3, "fold": { "atLeast": 2 } }
  ],
  "lenses": []
}`

func TestGraphHintsParseThePGOExample(t *testing.T) {
	hints, warnings, err := visuals.DecodeGraphHints("pgo", []byte(pgoGraphExample))
	require.NoError(t, err)
	require.Empty(t, warnings)
	require.NotNil(t, hints)

	clusterTier, podTier, jobTier, lag := 0, 2, 3, 1000.0
	when := []visuals.Selector{{Field: "pgo.cluster", Op: visuals.OpPresent}}
	require.Equal(t, []visuals.GraphRelationHint{{Type: "pgo.replicates", Role: "flow", First: "source"}}, hints.Relations)
	require.Equal(t, []visuals.GraphTypeHint{
		{Target: visuals.Target{Provider: "pgo", Type: "pgo::v1::PostgresCluster"}, Tier: &clusterTier},
		{
			Target: visuals.Target{Provider: "kubernetes", Type: "core::v1::Pod"}, When: when, Tier: &podTier,
			GroupBy: &visuals.GraphFactHint{Fact: "pgo.role"},
			Chips: []visuals.GraphChipHint{
				{Fact: "pgo.role"},
				{Fact: "pgo.lagMs", Format: "duration", AttentionAbove: &lag},
			},
		},
		{
			Target: visuals.Target{Provider: "kubernetes", Type: "batch::v1::Job"}, When: when, Tier: &jobTier,
			Fold: &visuals.GraphFoldHint{AtLeast: 2},
		},
	}, hints.Types)
	require.Empty(t, hints.Lenses)
}

// Nil means every relationship and is written "all"; an empty list means none.
func TestALensFilterKeepsAllApartFromNone(t *testing.T) {
	for _, c := range []struct {
		json string
		want visuals.GraphLensRelations
	}{
		{`"all"`, nil},
		{`[]`, visuals.GraphLensRelations{}},
		{`["owns","pgo.a"]`, visuals.GraphLensRelations{"owns", "pgo.a"}},
	} {
		got := visuals.GraphLensRelations{"before"}
		require.NoError(t, json.Unmarshal([]byte(c.json), &got), c.json)
		require.Equal(t, c.want, got)
		data, err := json.Marshal(got)
		require.NoError(t, err)
		require.Equal(t, c.json, string(data))
	}
	for _, bad := range []string{`"some"`, `""`, `null`, `1`, `[1]`, `{}`} {
		var got visuals.GraphLensRelations
		require.EqualError(t, json.Unmarshal([]byte(bad), &got), `relations is "all" or a list of relationship types`, bad)
	}
}

func TestAGraphSectionLargerThanAPackIsNotDecoded(t *testing.T) {
	padded := []byte(`{}` + strings.Repeat(" ", visuals.MaxGraphBytes))
	hints, warnings, err := visuals.DecodeGraphHints("pgo", padded)
	require.EqualError(t, err, "graph: the section is larger than 4 MiB")
	var problem *visuals.GraphHintError
	require.ErrorAs(t, err, &problem)
	require.Nil(t, hints)
	require.Nil(t, warnings)

	_, _, err = visuals.DecodeGraphHints("pgo", padded[:visuals.MaxGraphBytes])
	require.NoError(t, err)
}

// The lens filter has its own decoder, so it has its own bounds: it is not reached only through a graph section.
func TestALensFilterDecodedOnItsOwnIsBounded(t *testing.T) {
	var got visuals.GraphLensRelations
	err := got.UnmarshalJSON([]byte(`"all"` + strings.Repeat(" ", visuals.MaxGraphBytes)))
	require.EqualError(t, err, "relations is larger than 4 MiB")
	require.Nil(t, got)

	list := func(n int) []byte {
		return []byte("[" + strings.TrimSuffix(strings.Repeat(`"owns",`, n), ",") + "]")
	}
	require.NoError(t, got.UnmarshalJSON(list(256)))
	require.Len(t, got, 256)
	got = nil
	require.EqualError(t, got.UnmarshalJSON(list(257)), "relations has at most 256 relationship types")
	require.Nil(t, got)
}

func TestGraphHintsThatAreNotUTF8AreRefused(t *testing.T) {
	_, _, err := visuals.DecodeGraphHints("pgo", []byte("{\"types\":\"\xff\"}"))
	require.EqualError(t, err, "graph must be UTF-8")
}

func TestARefusalNamesNothingThePackWrote(t *testing.T) {
	const secret = "PRIVATE_DIAGNOSTIC_SENTINEL"
	for _, graph := range []string{
		`{"` + secret + `":1}`,
		`{"relations":[{"type":"` + secret + `","role":"flow","first":"source"}]}`,
		`{"types":[{"target":{"provider":"pgo","type":"a"},"form":"` + secret + `"}]}`,
		`{"types":[{"target":{"provider":"pgo","type":"a"},"fold":{"atLeast":"` + secret + `"}}]}`,
		`{"lenses":[{"id":"a","relations":"` + secret + `","lanes":true,"fold":{"dock":true,"stackAt":2}}]}`,
	} {
		_, _, err := visuals.DecodeGraphHints("pgo", []byte(graph))
		require.Error(t, err, graph)
		require.NotContains(t, err.Error(), secret)
	}
}

// The budget of a type's style is checked before the type's name, so the name it repeats can be of any length.
func TestARefusalCutsTheTypeNameItRepeats(t *testing.T) {
	name := strings.Repeat("a", 100_000)
	_, _, err := visuals.DecodeGraphHints("pgo",
		[]byte(`{"types":[{"target":{"provider":"pgo","type":"`+name+`"},"tier":1}]}`))
	require.EqualError(t, err, "graph.types: at most 296 declarations and 32768 bytes of hints in the style of the type "+
		`"`+name[:256]+`…"`)
}

// Verification prints the message, so it does not change from one run to the next.
func TestARefusalNamesTheFirstTypeOverItsBudget(t *testing.T) {
	heavy := strings.Repeat("a", 33_000)
	hints := make([]string, 20)
	for i := range hints {
		hints[i] = fmt.Sprintf(`{"target":{"provider":"pgo","type":"t%02d"},"chips":[{"fact":%q}]}`, len(hints)-1-i, heavy)
	}
	graph := []byte(`{"types":[` + strings.Join(hints, ",") + `]}`)
	for range 8 {
		_, _, err := visuals.DecodeGraphHints("pgo", graph)
		require.EqualError(t, err,
			`graph.types: at most 296 declarations and 32768 bytes of hints in the style of the type "t00"`)
	}
}

func TestARejectedPackLeavesTheBudgetForALaterOne(t *testing.T) {
	types := func(n int) *visuals.GraphHints {
		hints := make([]string, n)
		for i := range hints {
			hints[i] = fmt.Sprintf(`{"target":{"provider":"pgo","type":"t%d"},"tier":1}`, i)
		}
		out, _, err := visuals.DecodeGraphHints("pgo", []byte(`{"types":[`+strings.Join(hints, ",")+`]}`))
		require.NoError(t, err)
		return out
	}
	var budget visuals.GraphBudget
	require.NoError(t, budget.Add(nil))
	require.NoError(t, budget.Add(types(4000)))
	require.EqualError(t, budget.Add(types(97)), "graph.types: at most 4096 declarations per plugin")
	require.NoError(t, budget.Add(types(96)))
}
