package visuals_test

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/visuals"
)

// graphGoldenCase is one line of testdata/graph.golden: the graph sections of one plugin's packs, loaded in order
// into one budget, and what the host did with each before the code moved here. It is never regenerated from this
// package.
type graphGoldenCase struct {
	Name    string   `json:"name"`
	Plugin  string   `json:"plugin"`
	Packs   []string `json:"packs"`
	Results []struct {
		Message  string   `json:"message"` // empty when the hints are accepted
		Warnings []string `json:"warnings"`
		Hints    string   `json:"hints"` // the accepted hints, encoded again
	} `json:"results"`
}

func graphCases(t testing.TB) []graphGoldenCase {
	t.Helper()
	file, err := os.Open("testdata/graph.golden")
	require.NoError(t, err)
	defer file.Close()

	var cases []graphGoldenCase
	decoder := json.NewDecoder(file)
	for {
		var c graphGoldenCase
		if err = decoder.Decode(&c); errors.Is(err, io.EOF) {
			require.NotEmpty(t, cases)
			return cases
		}
		require.NoError(t, err)
		cases = append(cases, c)
	}
}

func TestGraphHintsAreAcceptedAndRefusedAsTheHostDid(t *testing.T) {
	for _, c := range graphCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			var budget visuals.GraphBudget
			require.Len(t, c.Results, len(c.Packs))
			for i, pack := range c.Packs {
				want := c.Results[i]
				hints, warnings, got := visuals.DecodeGraphHints(c.Plugin, []byte(pack))
				if got == nil {
					require.Equal(t, want.Warnings, warnings)
					got = budget.Add(hints)
				} else {
					require.Nil(t, hints)
					require.Nil(t, warnings)
				}
				if want.Message != "" {
					require.EqualError(t, got, want.Message)
					var problem *visuals.GraphHintError
					require.ErrorAs(t, got, &problem)
					continue
				}
				require.NoError(t, got)
				data, got := json.Marshal(hints)
				require.NoError(t, got)
				require.Equal(t, want.Hints, string(data))
			}
		})
	}
}
