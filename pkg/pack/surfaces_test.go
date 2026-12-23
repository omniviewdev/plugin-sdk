package pack_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/pack"
	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
)

func sdkIndex(t *testing.T) contract.Index {
	t.Helper()
	index, err := contract.SDKIndex()
	require.NoError(t, err)
	return index
}

// usesOf is the uses by surface.
func usesOf(t *testing.T, in pack.UsesInput) map[string]contract.Use {
	t.Helper()
	uses, err := pack.SDKUses(in)
	require.NoError(t, err)
	out := map[string]contract.Use{}
	for _, use := range uses {
		out[use.Surface] = use
	}
	return out
}

func TestEveryBackendCapabilityHasItsSurfaces(t *testing.T) {
	want := map[string][]string{
		"resource":   {"sdk/resource@5"},
		"exec":       {"sdk/exec-session@2"},
		"log":        {"sdk/logs@1", "sdk/logs-session@2"},
		"log.v2":     {"sdk/logs@2"},
		"metric":     {"sdk/metric-session@2", "sdk/metric-finite@2"},
		"networker":  {"sdk/networker-session@2"},
		"credential": {"sdk/credential@1"},
		"settings":   {"sdk/settings@1"},
		"signals":    {"sdk/signals@1"},
	}
	for _, name := range capability.Names() {
		if !capability.Capability(name).IsBackend() {
			continue
		}
		require.Contains(t, want, name, "a new backend capability needs a row in the table and here")
		uses := usesOf(t, pack.UsesInput{
			Index: sdkIndex(t), Binary: true, Described: []string{name},
			Manifest: []byte("id: a\ncapabilities: [" + name + "]\n"),
		})
		for _, surface := range append(want[name], "sdk/handshake@1", "sdk/plugin-info@1", "sdk/rpcmeta@2") {
			require.Contains(t, uses, surface, name)
		}
		require.Equal(t, []string{"capability:" + name}, uses["sdk/capabilities@1"].Items, name)
		require.Len(t, uses, len(want[name])+5, "%s: nothing else but capabilities and manifest", name)
	}
}

func TestManifestKeysAndRevisionsComeFromTheIndex(t *testing.T) {
	index := sdkIndex(t)
	manifest := "id: a\nversion: \"1\"\nmaintainers:\n  - name: m\ncapabilities: [themes]\n" +
		"themes:\n  families: [themes/a.theme.json]\n"
	uses := usesOf(t, pack.UsesInput{Index: index, Manifest: []byte(manifest)})
	require.Equal(t, []string{
		"key:capabilities", "key:id", "key:maintainers", "key:maintainers[].name", "key:themes",
		"key:themes.families", "key:version",
	}, uses["sdk/manifest@1"].Items)
	require.Contains(t, uses, "sdk/theme@3")
	require.NotContains(t, uses, "sdk/handshake@1", "a plugin with no binary speaks no protocol")
}

func TestARequiredRevisionIsTheHighestSinceOfWhatEveryBuildMustHave(t *testing.T) {
	// Two traits of later revisions, of which one is announced before it is stated.
	index := contract.Index{Surfaces: []contract.Snapshot{}}
	for _, surface := range sdkIndex(t).Surfaces {
		if surface.ID == "sdk/resource@5" {
			surface.Items = slices.Clone(surface.Items)
			for i := range surface.Items {
				switch surface.Items[i].Key {
				case "trait:health":
					surface.Items[i].Since = 3
				case "trait:agentValues":
					surface.Items[i].Since = 4
				}
			}
		}
		index.Surfaces = append(index.Surfaces, surface)
	}
	uses := usesOf(t, pack.UsesInput{
		Index: index, Binary: true, Described: []string{"resource"}, Traits: []string{"agentValues", "health"},
		Manifest: []byte("id: a\ncapabilities: [resource]\n"),
	})
	require.Equal(t, []string{"trait:agentValues", "trait:health"}, uses["sdk/resource@5"].Items)
	require.Equal(t, 3, uses["sdk/resource@5"].Required)
}

func TestAnItemTheIndexLacks(t *testing.T) {
	index := sdkIndex(t)
	_, err := pack.SDKUses(pack.UsesInput{
		Index: index, Binary: true, Described: []string{"resource"}, Traits: []string{"notATrait"},
		Manifest: []byte("id: a\ncapabilities: [resource]\n"),
	})
	require.ErrorContains(t, err, "sdk/resource@5")

	uses := usesOf(t, pack.UsesInput{Index: index, Manifest: []byte("id: a\nnot_a_key: 1\ncapabilities: [agent]\n")})
	require.Equal(t, []string{"key:capabilities", "key:id"}, uses["sdk/manifest@1"].Items)

	_, err = pack.SDKUses(pack.UsesInput{Index: contract.Index{}, Manifest: []byte("id: a\ncapabilities: [agent]\n")})
	require.Error(t, err, "an index with no such surface")
}
