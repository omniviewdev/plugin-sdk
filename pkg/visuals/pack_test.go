package visuals_test

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/visuals"
)

const (
	packPath = "visuals/pack.json"
	svg      = `<svg xmlns="http://www.w3.org/2000/svg"/>`
)

func packJSON(id, members string) string {
	return `{"schema":"` + visuals.PackSchema + `","id":"` + id + `"` + members + `}`
}

func parsePack(doc string, files map[string]string) (visuals.Pack, error) {
	bundle := fstest.MapFS{packPath: {Data: []byte(doc)}}
	for name, data := range files {
		bundle[name] = &fstest.MapFile{Data: []byte(data)}
	}
	return visuals.ParsePack("fixture", bundle, packPath)
}

func TestParsePackReadsAssetsBesideThePack(t *testing.T) {
	doc := packJSON("fixture/icons", `,"assets":[{"id":"logo","file":"icons/logo.svg","mode":"mask"}],`+
		`"types":[{"target":{"provider":"fixture","type":"pods"},"style":{"asset":"logo"}}],`+
		`"rules":[{"id":"red","target":{"provider":"fixture","type":"pods"},`+
		`"when":[{"field":"phase","op":"eq","value":"Failed"}],"style":{"tone":"red"}}],`+
		`"provenance":{"sources":["anything"]}`)
	pack, err := parsePack(doc, map[string]string{"visuals/icons/logo.svg": svg})
	require.NoError(t, err)
	require.Equal(t, []visuals.PackAsset{
		{ID: "logo", File: "visuals/icons/logo.svg", Mode: visuals.ModeMask, Data: []byte(svg)},
	}, pack.Assets)
	require.Equal(t, []string{"logo"}, pack.AssetIDs())
	require.Len(t, pack.Rules, 1)
	require.Equal(t, "fixture/icons/red", pack.Rules[0].ID)
}

func TestAGraphSectionLeavesTheOtherVisualsAsTheyWere(t *testing.T) {
	pack, err := parsePack(packJSON("fixture/existing",
		`,"types":[{"target":{"provider":"fixture","type":"clusters"},"style":{"icon":"box","tone":"blue"}}],`+
			`"rules":[{"id":"active","target":{"provider":"fixture","type":"clusters"},"style":{"tone":"green"}}]`), nil)
	require.NoError(t, err)
	require.Nil(t, pack.Graph)
	require.Empty(t, pack.GraphWarnings)
	require.Equal(t, []visuals.TypeStyle{{
		Target: visuals.Target{Provider: "fixture", Type: "clusters"},
		Style:  visuals.Style{Icon: "box", Tone: visuals.ToneBlue},
	}}, pack.Types)
}

// declaration is a plugin that declares packs, and the files of its bundle.
func declaration(files map[string]string, packs ...string) (config.PluginMeta, visuals.ReadFunc) {
	meta := config.PluginMeta{
		ID: "fixture", Capabilities: []string{"visuals"}, Visuals: &config.VisualsSpec{Packs: packs},
	}
	return meta, func(name string, _ int) ([]byte, error) {
		data, ok := files[name]
		if !ok {
			return nil, fmt.Errorf("%s does not exist", name)
		}
		return []byte(data), nil
	}
}

func TestTheCapabilityAndThePacksComeTogether(t *testing.T) {
	const message = "visuals capability requires a visuals.packs list of 1 to 32 files and vice versa"
	none := func(string, int) ([]byte, error) { return nil, os.ErrNotExist }
	packs := make([]string, visuals.MaxPluginPacks+1)
	for i := range packs {
		packs[i] = fmt.Sprintf("visuals/%d.json", i)
	}
	for name, meta := range map[string]config.PluginMeta{
		"a capability without packs": {ID: "fixture", Capabilities: []string{"visuals"}},
		"an empty list":              {ID: "fixture", Capabilities: []string{"visuals"}, Visuals: &config.VisualsSpec{}},
		"packs without the capability": {
			ID: "fixture", Visuals: &config.VisualsSpec{Packs: []string{packPath}},
		},
		"33 packs": {ID: "fixture", Capabilities: []string{"visuals"}, Visuals: &config.VisualsSpec{Packs: packs}},
	} {
		_, err := visuals.ValidateDeclared(meta, none)
		require.EqualError(t, err, message, name)
	}
	report, err := visuals.ValidateDeclared(config.PluginMeta{ID: "fixture"}, none)
	require.NoError(t, err)
	require.Equal(t, visuals.Report{Warnings: []string{}}, report)
}

func TestTwoPacksOfOnePluginDiffer(t *testing.T) {
	files := map[string]string{
		"visuals/a.json":     packJSON("fixture/a", ""),
		"visuals/A.json":     packJSON("fixture/b", ""),
		"visuals/again.json": packJSON("fixture/a", ""),
	}
	meta, read := declaration(files, "visuals/a.json", "visuals/A.json")
	_, err := visuals.ValidateDeclared(meta, read)
	require.EqualError(t, err, `duplicate visual pack path "visuals/A.json"`)

	meta, read = declaration(files, "visuals/a.json", "visuals/again.json")
	report, err := visuals.ValidateDeclared(meta, read)
	require.EqualError(t, err, `visuals/again.json: duplicate visual pack ID "fixture/a"`)
	require.Equal(t, 1, report.Packs)
}

func TestAnAssetStaysInTheBundle(t *testing.T) {
	asset := packJSON("fixture/x", `,"assets":[{"id":"logo","file":"../../secret.svg","mode":"mask"}]`)
	meta, read := declaration(map[string]string{"visuals/x.json": asset}, "visuals/x.json")
	_, err := visuals.ValidateDeclared(meta, func(name string, limit int) ([]byte, error) {
		require.Equal(t, "visuals/x.json", name, "read a file outside the bundle")
		return read(name, limit)
	})
	require.EqualError(t, err,
		`pack visuals/x.json: asset "logo" file is not a .svg or .png inside the bundle`)
}

func TestTheFixturePluginIsAccepted(t *testing.T) {
	root, err := os.OpenRoot("testdata/plugin")
	require.NoError(t, err)
	defer root.Close()
	manifest, err := root.Open("plugin.yaml")
	require.NoError(t, err)
	defer manifest.Close()
	var meta config.PluginMeta
	require.NoError(t, meta.Load(manifest))

	report, err := visuals.ValidateDeclared(meta, func(name string, _ int) ([]byte, error) {
		return root.ReadFile(name)
	})
	require.NoError(t, err)
	require.Equal(t, visuals.Report{
		Packs: 2, Relations: 1, Types: 2, Lenses: 1, WarningCount: 1,
		Warnings: []string{"visuals.packs[1]: graph.types[0].tier clamped to 15; use an integer from 0 to 15"},
	}, report)

	for _, file := range meta.Visuals.Packs {
		pack, parseErr := visuals.ParsePack(meta.ID, root.FS(), file)
		require.NoError(t, parseErr)
		require.Equal(t, meta.ID, pack.Plugin)
	}
}

func TestAVisualMemberIsAPackOrItsArtwork(t *testing.T) {
	longest := "visuals/" + strings.Repeat("a", 244) + ".svg" // 256 bytes
	tooLong := "visuals/" + strings.Repeat("a", 245) + ".svg"
	for name, limit := range map[string]int{
		"visuals/a.json":      4 << 20,
		"visuals/icons/a.svg": 256 << 10,
		"visuals/icons/a.png": 256 << 10,
		"visuals/a.yaml":      0,
		"icons/a.svg":         0,
		"visuals/../a.svg":    0,
		`visuals/a\b.svg`:     0,
		"visuals/a:b.svg":     0,
		"visuals/a\n.svg":     0,
		"visuals":             0,
		longest:               256 << 10,
		tooLong:               0,
	} {
		require.Equal(t, limit, visuals.MemberLimit(name), name)
	}
}

// The reader is the caller's, and it is told the limit; what it returns is measured all the same.
func TestAFileOverItsLimitIsNotDecoded(t *testing.T) {
	big := packJSON("fixture/a", "") + strings.Repeat(" ", 4<<20)
	meta, read := declaration(map[string]string{"visuals/a.json": big}, "visuals/a.json")
	_, err := visuals.ValidateDeclared(meta, read)
	require.EqualError(t, err, "pack visuals/a.json: visuals/a.json is larger than 4096 KiB")

	files := map[string]string{
		"visuals/a.json": packJSON("fixture/a", `,"assets":[{"id":"logo","file":"a.svg","mode":"mask"}]`),
		"visuals/a.svg":  strings.Repeat("a", 256<<10+1),
	}
	meta, read = declaration(files, "visuals/a.json")
	_, err = visuals.ValidateDeclared(meta, read)
	require.EqualError(t, err, `pack visuals/a.json: asset "logo": visuals/a.svg is larger than 256 KiB`)
}

func TestAPackRefusalCutsTheTextItRepeats(t *testing.T) {
	long := strings.Repeat("a", 100_000)
	_, err := parsePack(packJSON(long, ""), nil)
	require.EqualError(t, err, `pack visuals/pack.json: id "`+long[:256]+`…" is not "fixture/" followed by a name`)

	meta, read := declaration(nil, long)
	_, err = visuals.ValidateDeclared(meta, read)
	require.EqualError(t, err, `invalid visual pack path "`+long[:256]+`…"`)

	_, err = visuals.ParsePack("fixture", fstest.MapFS{}, long)
	require.EqualError(t, err, `pack path "`+long[:256]+`…" is not a .json file inside the bundle`)
}
