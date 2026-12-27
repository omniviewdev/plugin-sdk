package pack_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/pack"
	"github.com/omniviewdev/plugin-sdk/pkg/visuals"
)

const namingChecks = `schema: omniview.checks/v1
checks:
  - id: data-only/node.not-ready
    version: 1.0.0
    title: Node is not ready
    description: A node reports that it is not ready.
    category: availability
    class: nodes.condition.not-ready
    severity: fatal
    maturity: stable
    target: { provider: example, type: core::v1::Node }
    bind:
      open:
        findings: { of: self, checks: [data-only/node.drift, example/node.kept] }
    when: self.facts.ready == false && size(open) > 0
    message: "Node {self.facts.name} is not ready"
    fixes:
      - id: cordon
        title: Cordon the node
        action: { plugin: data-only, id: node.cordon }
        verify: { within: 5m }
        rollback:
          action: { plugin: data-only, id: node.uncordon }
        automation: eligible
      - id: delete-node
        title: Delete the node
        action: { plugin: omniview, id: omniview/resource.delete.v1 }
        target: self
        verify: { within: 5m }
        rollback: { none: true, reason: A deleted node cannot be restored }
        automation: never
  - id: data-only/node.drift
    version: 1.0.0
    title: Node drifted
    description: A node differs from what was declared.
    category: availability
    class: nodes.condition.drift
    severity: warning
    maturity: stable
    target: { provider: example, type: core::v1::Node }
    when: self.facts.drifted == true
    message: "Node {self.facts.name} drifted"
`

func TestStampingMovesWhatNamesThePlugin(t *testing.T) {
	src := source(t, "data-only")
	put(t, src.Dir, "checks/nodes.yaml", namingChecks)
	src.ID = "other"
	_, _, members := written(t, src)
	got := members["checks/nodes.yaml"].content
	require.NotContains(t, got, "data-only")
	require.Contains(t, got, "checks: [other/node.drift, example/node.kept]")
	require.Equal(t, 2, strings.Count(got, "plugin: other,"))
	require.Contains(t, got, "plugin: omniview,")
}

func TestStampingNeverDropsASecondDocument(t *testing.T) {
	for _, id := range []string{"", "other"} {
		src := source(t, "data-only")
		put(t, src.Dir, "checks/nodes.yaml", namingChecks+"---\nschema: omniview.checks/v1\n")
		src.ID = id
		require.Equal(t, "checks/nodes.yaml", refused(t, src)[0].File, "id %q", id)
	}
}

func TestAVersionIsWrittenIntoAManifestThatHasNone(t *testing.T) {
	src := source(t, "ui-only")
	put(t, src.Dir, "plugin.yaml", "id: ui-only\nname: UI only\ncapabilities: [ui]\n")
	src.Version = "2.0.0"
	collected, err := pack.Collect(src)
	require.NoError(t, err)
	require.Equal(t, "2.0.0", collected.Manifest.Version)
}

// The shape of the Kubernetes kinds pack: graph hints and styles that target a resource provider named as the plugin.
const kindsPack = `{
  "schema": "omniview.visuals/v1",
  "id": "data-only/icons",
  "assets": [{ "id": "box", "file": "icons/box.svg", "mode": "mask" }],
  "types": [{ "target": { "provider": "data-only", "type": "boxes" }, "style": { "asset": "box" } }],
  "graph": {
    "types": [{ "target": { "provider": "data-only", "type": "boxes" }, "tier": 0 }]
  }
}
`

// A host drops at load a pack whose graph names another provider with no selector, so the graph targets move with the
// id. The styles keep the provider that the resources have.
func TestAStampedPackLoadsUnderItsNewID(t *testing.T) {
	src := source(t, "data-only")
	put(t, src.Dir, "visuals/icons.json", kindsPack)
	src.ID = "data-only-preview"
	_, _, members := written(t, src)
	got := members["visuals/icons.json"].content
	loaded, err := visuals.ParsePack("data-only-preview", fstest.MapFS{
		"visuals/icons.json":    {Data: []byte(got)},
		"visuals/icons/box.svg": {Data: []byte(members["visuals/icons/box.svg"].content)},
	}, "visuals/icons.json")
	require.NoError(t, err)
	require.NotNil(t, loaded.Graph)
	want := strings.Replace(kindsPack, `"id": "data-only/`, `"id": "data-only-preview/`, 1)
	graphAt := strings.Index(want, `"graph"`)
	want = want[:graphAt] + strings.Replace(want[graphAt:], `"data-only"`, `"data-only-preview"`, 1)
	require.Equal(t, want, got, "no other byte changes")
}

func TestAnIconIsOneThatAHostServes(t *testing.T) {
	withIcon := func(t *testing.T, value string) pack.Source {
		t.Helper()
		src := source(t, "data-only")
		manifest, err := os.ReadFile(filepath.Join(src.Dir, "plugin.yaml"))
		require.NoError(t, err)
		put(t, src.Dir, "plugin.yaml", strings.Replace(string(manifest), "icon.svg", value, 1))
		return src
	}
	for name, c := range map[string]struct{ path, content string }{
		"a secret":            {".env", "TOKEN=c4n4ry"},
		"a text":              {"icon.txt", "x"},
		"too large":           {"big.svg", "<svg>" + strings.Repeat("a", 256<<10) + "</svg>"},
		"not what it says":    {"fake.png", "<svg></svg>"},
		"a page":              {"page.svg", "<html></html>"},
		"a path a host drops": {"icon.svg?v=1", ""},
	} {
		t.Run(name, func(t *testing.T) {
			src := withIcon(t, `"`+c.path+`"`)
			if c.content != "" {
				put(t, src.Dir, c.path, c.content)
			}
			findings := refused(t, src)
			require.Equal(t, "K010", findings[0].Rule)
			require.NotContains(t, findings[0].Message, "c4n4ry")
		})
	}
	_, names, _ := written(t, withIcon(t, "https://example.com/icon.svg"))
	require.NotContains(t, names, "icon.svg")

	theme := source(t, "theme")
	put(t, theme.Dir, "icon.svg", `<svg xmlns="http://www.w3.org/2000/svg"/>`)
	manifest, err := os.ReadFile(filepath.Join(theme.Dir, "plugin.yaml"))
	require.NoError(t, err)
	put(t, theme.Dir, "plugin.yaml", string(manifest)+"icon_url: icon.svg\n")
	require.Equal(t, "K010", refused(t, theme)[0].Rule, "a host refuses an icon in a theme bundle")
}

// An icon with nothing drawn in it is an empty box wherever the host draws it, in place of the glyph that would
// stand for a plugin with no icon.
func TestAnSVGIconDrawsSomething(t *testing.T) {
	icon := func(t *testing.T, content string) pack.Source {
		t.Helper()
		src := source(t, "data-only")
		put(t, src.Dir, "icon.svg", content)
		return src
	}
	const open = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 8 8">`
	for name, content := range map[string]string{
		"no element":             open + `</svg>`,
		"self-closed":            `<svg xmlns="http://www.w3.org/2000/svg"/>`,
		"groups and words":       open + `<title>Acme</title><g><g/></g><style>path{fill:red}</style></svg>`,
		"a path with no outline": open + `<path d=" "/><path/></svg>`,
		"only definitions": open + `<defs><g><path d="M0 0h8v8z"/></g></defs><symbol><circle r="4"/></symbol>` +
			`<clipPath><rect width="1" height="1"/></clipPath></svg>`,
		"a commented shape": open + `<!-- <rect width="1" height="1"/> --></svg>`,
	} {
		t.Run(name, func(t *testing.T) {
			findings := refused(t, icon(t, content))
			require.Equal(t, "K010", findings[0].Rule)
			require.Contains(t, findings[0].Message, "nothing drawn")
		})
	}
	for name, content := range map[string]string{
		"a path":                    open + `<g><path d="M0 0h8v8z"/></g></svg>`,
		"a use of a definition":     open + `<defs><path id="a" d="M0 0h8v8z"/></defs><use href="#a"/></svg>`,
		"a shape after definitions": open + `<defs><g/></defs><circle cx="4" cy="4" r="4"/></svg>`,
		"an embedded picture":       open + `<image href="data:image/png;base64,AA==" width="8" height="8"/></svg>`,
		"a doctype and named space": `<?xml version="1.0" encoding="ISO-8859-1"?>` +
			`<!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "x.dtd">` + open + `<text>a&nbsp;b</text></svg>`,
		"elements named by prefix": `<svg xmlns:s="http://www.w3.org/2000/svg"><s:rect width="1" height="1"/></svg>`,
	} {
		t.Run(name, func(t *testing.T) {
			written(t, icon(t, content))
		})
	}
}

func TestAnIconThatTheUIBuiltIsThatFile(t *testing.T) {
	src := source(t, "ui-only")
	put(t, src.UIDir, "assets/icon.svg", `<svg xmlns="http://www.w3.org/2000/svg"><rect width="1" height="1"/></svg>`)
	src.UIFiles = uiFiles(t, src.UIDir, "assets/views.js", "assets/icon.svg")
	put(t, src.Dir, "plugin.yaml", "id: ui-only\nversion: 0.1.0\ncapabilities: [ui]\nicon_url: assets/icon.svg\n")
	_, names, _ := written(t, src)
	require.Equal(t, []string{"plugin.yaml", "assets/icon.svg", "assets/views.js"}, names)
}

func TestAThemeBundlesDocumentsAreBounded(t *testing.T) {
	for _, name := range []string{"README.md", "LICENSE"} {
		src := source(t, "theme")
		put(t, src.Dir, name, strings.Repeat("a", 256<<10+1))
		_, err := pack.Collect(src)
		require.Error(t, err, name)
	}
}

func TestTwoFamiliesWithOneIDAreRefused(t *testing.T) {
	src := source(t, "theme")
	family, err := os.ReadFile(filepath.Join(src.Dir, "themes", "arctic.theme.json"))
	require.NoError(t, err)
	put(t, src.Dir, "themes/again.theme.json", string(family))
	manifest, err := os.ReadFile(filepath.Join(src.Dir, "plugin.yaml"))
	require.NoError(t, err)
	put(t, src.Dir, "plugin.yaml", string(manifest)+"    - themes/again.theme.json\n")
	findings := refused(t, src)
	require.Equal(t, "K010", findings[0].Rule)
	require.Equal(t, "themes/again.theme.json", findings[0].File)
}

func TestTheUIAndItsFilesGoTogether(t *testing.T) {
	src := source(t, "ui-only")
	src.UIFiles = nil
	_, err := pack.Collect(src)
	require.ErrorContains(t, err, "UI")

	with := source(t, "data-only")
	ui := source(t, "ui-only")
	with.UIDir, with.UIFiles = ui.UIDir, ui.UIFiles
	_, err = pack.Collect(with)
	require.ErrorContains(t, err, "UI")
}

func TestAnOptionalDocumentHasItsExactName(t *testing.T) {
	src := source(t, "ui-only")
	put(t, src.Dir, "readme.md", "# Lower\n")
	put(t, src.Dir, "License", "x\n")
	_, names, _ := written(t, src)
	require.Equal(t, []string{"plugin.yaml", "assets/views.js"}, names)
}

func TestEveryPartOfANameIsPortable(t *testing.T) {
	for _, name := range []string{
		"con", "a/NUL.txt", "Com1.json", "lpt9", "a.", "a /b", "a ", "what?", "a*b", "a<b", "a>b", "a|b", `a"b`,
		"caf\u00e9", "cafe\u0301", "a\tb",
	} {
		out := filepath.Join(t.TempDir(), "a.tar.gz")
		require.Error(t, pack.Write(out, []pack.Member{pack.NewMember(name, nil)}), "%q", name)
	}
	out := filepath.Join(t.TempDir(), "a.tar.gz")
	require.NoError(t, pack.Write(out, []pack.Member{pack.NewMember("console/com10.a-b_c @1+.js", nil)}))
}

func TestADataOnlyPluginHoldsNothingThatLooksLikeABinary(t *testing.T) {
	for _, path := range []string{"bin/icon.svg", "backend/bin/icon.svg"} {
		src := source(t, "data-only")
		put(t, src.Dir, path, `<svg xmlns="http://www.w3.org/2000/svg"><rect width="1" height="1"/></svg>`)
		manifest, err := os.ReadFile(filepath.Join(src.Dir, "plugin.yaml"))
		require.NoError(t, err)
		put(t, src.Dir, "plugin.yaml", strings.Replace(string(manifest), "icon.svg", path, 1))
		_, err = pack.Collect(src)
		require.Error(t, err, path)
	}
}

func TestAReadFailureIsNotAFindingAboutTheFile(t *testing.T) {
	src := source(t, "data-only")
	art := filepath.Join(src.Dir, "visuals", "icons", "box.svg")
	require.NoError(t, os.Remove(art))
	require.NoError(t, os.Mkdir(art, 0o750))
	_, err := pack.Collect(src)
	require.Error(t, err)
	var invalid *pack.InvalidError
	require.NotErrorAs(t, err, &invalid)
}

func TestADiskWithoutHardLinksStillGetsItsArchive(t *testing.T) {
	restore := pack.SetLink(func(string, string) error { return os.ErrPermission })
	defer restore()
	out := filepath.Join(t.TempDir(), "a.tar.gz")
	members := []pack.Member{pack.NewMember(contract.FactsFile, []byte("x"))}
	require.NoError(t, pack.Write(out, members))
	_, got := read(t, out)
	require.Equal(t, "x", got[contract.FactsFile].content)
	require.ErrorIs(t, pack.Write(out, members), os.ErrExist)
	left, err := os.ReadDir(filepath.Dir(out))
	require.NoError(t, err)
	require.Len(t, left, 1)
}
