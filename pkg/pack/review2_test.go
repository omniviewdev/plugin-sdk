package pack_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/pack"
)

// A UI file that another member's name already holds is still checked against its own digest, and is what is written.
func TestEveryListedUIFileIsCheckedUnderItsName(t *testing.T) {
	const svg = `<svg xmlns="http://www.w3.org/2000/svg"><rect width="1" height="1"/></svg>`
	held := func(t *testing.T, built string) pack.Source {
		t.Helper()
		src := source(t, "ui-only")
		put(t, src.Dir, "plugin.yaml", "id: ui-only\nversion: 0.1.0\ncapabilities: [ui]\nicon_url: assets/icon.svg\n")
		put(t, src.Dir, "assets/LICENSE", "the source's\n")
		put(t, src.UIDir, "assets/icon.svg", svg)
		put(t, src.UIDir, "assets/LICENSE", built)
		src.UIFiles = uiFiles(t, src.UIDir, "assets/views.js", "assets/icon.svg", "assets/LICENSE")
		return src
	}
	_, err := pack.Collect(held(t, "the build's\n"))
	require.ErrorContains(t, err, "assets/LICENSE")

	src := held(t, "the source's\n")
	collected, err := pack.Collect(src)
	require.NoError(t, err)
	put(t, src.UIDir, "assets/LICENSE", "the changed!\n")
	require.Error(t, pack.Write(filepath.Join(t.TempDir(), "a.tar.gz"), collected.Members))
}

const ownedGraphPack = `{
  "schema": "omniview.visuals/v1",
  "id": "data-only/icons",
  "assets": [{ "id": "box", "file": "icons/box.svg", "mode": "mask" }],
  "types": [{ "target": { "provider": "data-only", "type": "boxes" }, "style": { "asset": "box" } }],
  "graph": {
    "relations": [{ "type": "data-only.holds", "role": "hierarchy", "first": "source" }],
    "types": [{
      "target": { "provider": "example", "type": "boxes" },
      "when": [{ "field": "data-only.state", "op": "eq", "value": "data-only.state" }],
      "tier": 0
    }],
    "lenses": [{
      "id": "held", "label": "Held", "spine": ["hierarchy"], "lanes": false, "direction": "down",
      "groupBy": [{ "by": "relation", "type": "data-only.holds" }],
      "fold": { "dock": false, "stackAt": 8 },
      "relations": ["data-only.holds", "core.owns"]
    }]
  }
}
`

func TestOwnedRelationTypesAndFactsMoveWithTheID(t *testing.T) {
	src := source(t, "data-only")
	put(t, src.Dir, "visuals/icons.json", ownedGraphPack)
	src.ID = "other"
	_, _, members := written(t, src)
	got := members["visuals/icons.json"].content
	want := strings.NewReplacer(
		`"id": "data-only/`, `"id": "other/`,
		`"type": "data-only.holds"`, `"type": "other.holds"`,
		`"field": "data-only.state"`, `"field": "other.state"`,
		`["data-only.holds",`, `["other.holds",`,
	).Replace(ownedGraphPack)
	require.Equal(t, want, got, "a selector's value and a style's target stay")
}

// A disk with no hard links publishes a whole archive or none, under a lock that two writers cannot both hold.
func TestAWriteWithoutHardLinksTakesTheLock(t *testing.T) {
	restore := pack.SetLink(func(string, string) error { return os.ErrPermission })
	defer restore()
	out := filepath.Join(t.TempDir(), "a.tar.gz")
	require.NoError(t, os.WriteFile(out+".lock", nil, 0o600))
	err := pack.Write(out, []pack.Member{pack.NewMember("plugin.yaml", nil)})
	require.ErrorContains(t, err, "lock")
	require.NoFileExists(t, out)
}

func TestADataOnlyPluginHasNoFileNamedAsABinaryFolder(t *testing.T) {
	for _, name := range []string{"bin", "backend/bin"} {
		src := source(t, "data-only")
		put(t, src.Dir, "plugin.yaml", "id: data-only\nversion: 0.1.0\ncapabilities: [agent]\nagent:\n"+
			"  instructions: agent/instructions.md\n")
		put(t, src.Dir, name, "x")
		_, err := pack.Collect(src)
		require.NoError(t, err, "a file that nothing declares is not packed")
		require.Error(t, pack.CheckDataOnly([]pack.Member{pack.NewMember(name, nil)}), name)
	}
}

func TestAThemeBundlesIconMayBeOneOfItsVisuals(t *testing.T) {
	src := source(t, "theme")
	put(t, src.Dir, "plugin.yaml", "id: fixture-theme\nversion: 0.1.0\nname: Theme\ncapabilities: [themes, visuals]\n"+
		"icon_url: visuals/icons/box.svg\nthemes:\n  families: [themes/arctic.theme.json]\n"+
		"visuals:\n  packs: [visuals/icons.json]\n")
	put(t, src.Dir, "visuals/icons.json", `{"schema":"omniview.visuals/v1","id":"fixture-theme/icons",`+
		`"assets":[{"id":"box","file":"icons/box.svg","mode":"mask"}],`+
		`"provenance":{"artwork":"drawn for this test"}}`)
	put(t, src.Dir, "visuals/icons/box.svg",
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><rect width="4" height="4"/></svg>`)
	_, names, _ := written(t, src)
	require.Contains(t, names, "visuals/icons/box.svg")
}
