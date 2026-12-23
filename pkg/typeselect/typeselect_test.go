package typeselect_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/typeselect"
)

// cases is testdata/cases.json, which every other reader of the grammar is held to as well.
type cases struct {
	Valid []struct {
		Pattern string `json:"pattern"`
		Valid   bool   `json:"valid"`
	} `json:"valid"`
	Matches []struct {
		Pattern string `json:"pattern"`
		Type    string `json:"type"`
		Matches bool   `json:"matches"`
	} `json:"matches"`
	Overlaps []struct {
		A        string `json:"a"`
		B        string `json:"b"`
		Overlaps bool   `json:"overlaps"`
	} `json:"overlaps"`
	Covers []struct {
		A      string `json:"a"`
		B      string `json:"b"`
		Covers bool   `json:"covers"`
	} `json:"covers"`
	Compare []struct {
		A     string `json:"a"`
		B     string `json:"b"`
		Order int    `json:"order"`
	} `json:"compare"`
}

func TestCases(t *testing.T) {
	data, err := os.ReadFile("testdata/cases.json")
	require.NoError(t, err)
	var table cases
	require.NoError(t, json.Unmarshal(data, &table))

	for _, c := range table.Valid {
		assert.Equal(t, c.Valid, typeselect.Valid(c.Pattern), "Valid(%q)", c.Pattern)
	}
	for _, c := range table.Matches {
		assert.Equal(t, c.Matches, typeselect.Matches(c.Pattern, c.Type), "Matches(%q, %q)", c.Pattern, c.Type)
	}
	for _, c := range table.Overlaps {
		assert.Equal(t, c.Overlaps, typeselect.Overlaps(c.A, c.B), "Overlaps(%q, %q)", c.A, c.B)
		assert.Equal(t, c.Overlaps, typeselect.Overlaps(c.B, c.A), "Overlaps(%q, %q)", c.B, c.A)
	}
	for _, c := range table.Covers {
		assert.Equal(t, c.Covers, typeselect.Covers(c.A, c.B), "Covers(%q, %q)", c.A, c.B)
	}
	for _, c := range table.Compare {
		assert.Equal(t, c.Order, typeselect.Compare(c.A, c.B), "Compare(%q, %q)", c.A, c.B)
		assert.Equal(t, -c.Order, typeselect.Compare(c.B, c.A), "Compare(%q, %q)", c.B, c.A)
	}
}

// What one selector covers, it matches.
func FuzzCovers(f *testing.F) {
	f.Add("*", "a/*", "a/b")
	f.Add("a/*", "a/b/*", "a/b/c")
	f.Add("a/*", "a/b", "a/b")
	f.Add("k8s:/*", "k8s:/pods", "k8s:/pods")
	f.Fuzz(func(t *testing.T, a, b, typ string) {
		if typeselect.Covers(a, b) && typeselect.Matches(b, typ) && !typeselect.Matches(a, typ) {
			t.Fatalf("Covers(%q, %q) and Matches(%q, %q), but not Matches(%q, %q)", a, b, b, typ, a, typ)
		}
		if typeselect.Covers(a, b) && !typeselect.Overlaps(a, b) {
			t.Fatalf("Covers(%q, %q) without Overlaps", a, b)
		}
	})
}
