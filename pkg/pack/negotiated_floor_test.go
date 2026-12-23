package pack_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/pack"
)

// without is this build's index as a build from before the trait holds it: the surface at the earlier revision, with
// neither the trait nor its marker.
func without(t *testing.T, trait string) contract.Index {
	t.Helper()
	index, err := contract.SDKIndex()
	require.NoError(t, err)
	older := index
	older.Surfaces = slices.Clone(index.Surfaces)
	for i, surface := range older.Surfaces {
		if !strings.HasPrefix(surface.ID, "sdk/resource@") {
			continue
		}
		since := 0
		for _, item := range surface.Items {
			if item.Key == "trait:"+trait {
				since = item.Since
			}
		}
		require.Positive(t, since, trait)
		surface.Revision = since - 1
		surface.Items = slices.DeleteFunc(slices.Clone(surface.Items), func(item contract.Item) bool {
			return item.Since > surface.Revision
		})
		older.Surfaces[i] = surface
	}
	return older
}

// A trait that is announced before it is stated is lost on a build that lacks it, and the plugin loads: it never
// raises the revision that the plugin needs, beside traits that every build has.
func TestANegotiatedTraitRaisesNoRequiredRevision(t *testing.T) {
	index, err := contract.SDKIndex()
	require.NoError(t, err)
	// actionAccess of v0.65.0 is of revision 0, which every build of the major has, and raises nothing either way.
	for _, trait := range []string{"actionRevision", "agentValues"} {
		t.Run(trait, func(t *testing.T) {
			uses, refused := pack.SDKUses(pack.UsesInput{
				Index: index, Binary: true, Described: []string{"resource"},
				Traits:   []string{"actionAccess", "health", trait},
				Manifest: []byte("id: a\nversion: 1.0.0\ncapabilities: [resource]\n"),
			})
			require.NoError(t, refused)
			older := without(t, trait)
			facts := contract.Facts{
				Format: contract.FactsFormat, Plugin: contract.Plugin{ID: "a", Version: "1.0.0"},
				Uses: slices.DeleteFunc(uses, func(u contract.Use) bool {
					return !strings.HasPrefix(u.Surface, "sdk/resource@")
				}),
			}
			report := contract.Check(facts, older)
			require.False(t, report.Refused(), "%+v", report.Findings)
		})
	}
}
