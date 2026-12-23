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

// later is this build's index as a build of the SDK after it holds it: two traits that this one does not know, at a
// later revision, one of which is announced before it is stated.
func later(t *testing.T) contract.Index {
	t.Helper()
	index, err := contract.SDKIndex()
	require.NoError(t, err)
	newer := index
	newer.Surfaces = slices.Clone(index.Surfaces)
	for i, surface := range newer.Surfaces {
		if !strings.HasPrefix(surface.ID, "sdk/resource@") {
			continue
		}
		surface.Revision++
		surface.Items = append(slices.Clone(surface.Items),
			contract.Item{Key: contract.NegotiatedKey("trait:laterAnnounced"), Since: surface.Revision},
			contract.Item{Key: "trait:laterAnnounced", Since: surface.Revision},
			contract.Item{Key: "trait:laterRequired", Since: surface.Revision},
		)
		slices.SortFunc(surface.Items, func(a, b contract.Item) int { return strings.Compare(a.Key, b.Key) })
		newer.Surfaces[i] = surface
	}
	return newer
}

// A host that was released before a trait was made accepts a plugin that states it, and only the plugin's own file can
// say so: a feature that is announced before it is stated is not among what the plugin requires. One that is not is.
func TestAPluginRequiresNoNegotiatedTrait(t *testing.T) {
	index, err := contract.SDKIndex()
	require.NoError(t, err)
	for name, c := range map[string]struct {
		trait   string
		refused bool
	}{
		"announced before it is stated": {"laterAnnounced", false},
		"a trait that a host must know": {"laterRequired", true},
	} {
		t.Run(name, func(t *testing.T) {
			uses, refused := pack.SDKUses(pack.UsesInput{
				Index: later(t), Binary: true, Described: []string{"resource"}, Traits: []string{"health", c.trait},
				Manifest: []byte("id: a\nversion: 1.0.0\ncapabilities: [resource]\n"),
			})
			require.NoError(t, refused)
			facts := contract.Facts{
				Format: contract.FactsFormat, Plugin: contract.Plugin{ID: "a", Version: "1.0.0"},
				Uses: slices.DeleteFunc(uses, func(u contract.Use) bool {
					return !strings.HasPrefix(u.Surface, "sdk/resource@")
				}),
			}
			report := contract.Check(facts, index)
			require.Equal(t, c.refused, report.Refused(), "%+v", report.Findings)
		})
	}
}
