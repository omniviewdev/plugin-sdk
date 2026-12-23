package pack_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/pack"
	"github.com/omniviewdev/plugin-sdk/pkg/theme"
)

// fixture is a copy of testdata/<name> that the test may change.
func fixture(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.CopyFS(dir, os.DirFS(filepath.Join("testdata", name))))
	return dir
}

func put(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(name))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

func uiFiles(t *testing.T, dir string, names ...string) []contract.UIFile {
	t.Helper()
	files := make([]contract.UIFile, len(names))
	for i, name := range names {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		require.NoError(t, err)
		sum := sha256.Sum256(data)
		files[i] = contract.UIFile{Path: name, SHA256: hex.EncodeToString(sum[:])}
	}
	return files
}

// source is the source of a fixture, with the UI and binary that its kind has.
func source(t *testing.T, name string) pack.Source {
	t.Helper()
	dir := fixture(t, name)
	src := pack.Source{Dir: dir}
	if name == "ui-only" || name == "backend" {
		src.UIDir = filepath.Join(dir, "ui")
		src.UIFiles = uiFiles(t, src.UIDir, "assets/views.js")
	}
	if name == "backend" {
		put(t, dir, "build/plugin", "not really a binary")
		src.Binary = filepath.Join(dir, "build", "plugin")
	}
	return src
}

type entry struct {
	mode    int64
	content string
}

// read is an archive's members by name, and their names in the archive's order.
func read(t *testing.T, path string) ([]string, map[string]entry) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	compressed, err := gzip.NewReader(bytes.NewReader(data))
	require.NoError(t, err)
	require.Empty(t, compressed.Name)
	require.True(t, compressed.ModTime.IsZero())
	archive := tar.NewReader(compressed)
	var names []string
	members := map[string]entry{}
	for {
		header, next := archive.Next()
		if errors.Is(next, io.EOF) {
			return names, members
		}
		require.NoError(t, next)
		require.Equal(t, byte(tar.TypeReg), header.Typeflag, header.Name)
		require.Equal(t, tar.FormatUSTAR, header.Format, header.Name)
		require.Equal(t, time.Unix(0, 0), header.ModTime, header.Name)
		require.Zero(t, header.Uid+header.Gid, header.Name)
		require.Empty(t, header.Uname+header.Gname, header.Name)
		content, failed := io.ReadAll(archive)
		require.NoError(t, failed)
		names = append(names, header.Name)
		members[header.Name] = entry{mode: header.Mode, content: string(content)}
	}
}

func written(t *testing.T, src pack.Source, extra ...pack.Member) (string, []string, map[string]entry) {
	t.Helper()
	collected, err := pack.Collect(src)
	require.NoError(t, err)
	out := filepath.Join(t.TempDir(), "plugin.tar.gz")
	require.NoError(t, pack.Write(out, append(collected.Members, extra...)))
	names, members := read(t, out)
	return out, names, members
}

func TestMembersOfEachFixture(t *testing.T) {
	golden := map[string][]string{
		"data-only": {
			"plugin.yaml", "LICENSE", "README.md", "agent/instructions.md", "checks/nodes.yaml", "icon.svg",
			"visuals/LICENSE", "visuals/icons.json", "visuals/icons/box.svg",
		},
		"ui-only": {"plugin.yaml", "assets/views.js"},
		"theme":   {"plugin.yaml", "LICENSE", "README.md", "themes/arctic.theme.json"},
		"backend": {"plugin.yaml", "NOTICE", "assets/views.js", "bin/plugin"},
	}
	for name, want := range golden {
		t.Run(name, func(t *testing.T) {
			_, names, members := written(t, source(t, name))
			require.Equal(t, want, names)
			for member, got := range members {
				mode := int64(0o644)
				if member == "bin/plugin" {
					mode = 0o755
				}
				require.Equal(t, mode, got.mode, member)
			}
		})
	}
}

func TestTwoRunsWriteTheSameBytes(t *testing.T) {
	for _, name := range []string{"data-only", "backend"} {
		first, _, _ := written(t, source(t, name))
		second, _, _ := written(t, source(t, name))
		a, err := os.ReadFile(first)
		require.NoError(t, err)
		b, err := os.ReadFile(second)
		require.NoError(t, err)
		require.Equal(t, a, b, name)
	}
}

func TestAWindowsBinaryHasItsName(t *testing.T) {
	src := source(t, "backend")
	src.Windows = true
	_, names, _ := written(t, src)
	require.Contains(t, names, "bin/plugin.exe")
}

func TestExtraMembersFollowTheManifest(t *testing.T) {
	_, names, members := written(t, source(t, "ui-only"), pack.NewMember(contract.FactsFile, []byte("{}\n")))
	require.Equal(t, []string{"plugin.yaml", "contract.json", "assets/views.js"}, names)
	require.Equal(t, "{}\n", members["contract.json"].content)
}

func TestAThemeBundleHoldsOnlyWhatAHostAllows(t *testing.T) {
	_, names, members := written(t, source(t, "theme"), pack.NewMember(contract.FactsFile, []byte("{}\n")))
	require.Equal(t,
		[]string{"plugin.yaml", "contract.json", "LICENSE", "README.md", "themes/arctic.theme.json"}, names)
	require.NoError(t, theme.ValidateArchiveText([]byte(members["LICENSE"].content)))
	require.NoError(t, theme.ValidateArchiveText([]byte(members["README.md"].content)))
}

func TestWriteNeverReplacesAnArchive(t *testing.T) {
	out := filepath.Join(t.TempDir(), "plugin.tar.gz")
	require.NoError(t, os.WriteFile(out, []byte("keep"), 0o600))
	require.Error(t, pack.Write(out, []pack.Member{pack.NewMember("plugin.yaml", []byte("x"))}))
	kept, err := os.ReadFile(out)
	require.NoError(t, err)
	require.Equal(t, "keep", string(kept))
	left, err := os.ReadDir(filepath.Dir(out))
	require.NoError(t, err)
	require.Len(t, left, 1, "no temporary file stays")
}

func TestWriteRefusesNamesThatAHostWouldNotExtractAsThey(t *testing.T) {
	for name, members := range map[string][]string{
		"a case-folded pair":  {"visuals/a.svg", "visuals/A.svg"},
		"case-folded folders": {"visuals/a.svg", "Visuals/b.svg"},
		"a file and a folder": {"visuals", "visuals/a.svg"},
		"a path out":          {"../a"},
		"an absolute path":    {"/a"},
		"the data folder":     {"data/a"},
		"the store folder":    {"Store/a"},
		"a name USTAR can't":  {strings.Repeat("a", 101)},
	} {
		t.Run(name, func(t *testing.T) {
			all := make([]pack.Member, len(members))
			for i, member := range members {
				all[i] = pack.NewMember(member, nil)
			}
			out := filepath.Join(t.TempDir(), "plugin.tar.gz")
			require.Error(t, pack.Write(out, all))
			require.NoFileExists(t, out)
		})
	}
}

func TestAnUndeclaredFileInAgentFails(t *testing.T) {
	src := source(t, "data-only")
	put(t, src.Dir, "agent/extra.md", "not declared")
	findings := refused(t, src)
	require.Equal(t, "agent/extra.md", findings[0].File)
}

// refused is the findings that stop the pack of a source.
func refused(t *testing.T, src pack.Source) []contract.Finding {
	t.Helper()
	_, err := pack.Collect(src)
	var invalid *pack.InvalidError
	require.ErrorAs(t, err, &invalid)
	require.NotEmpty(t, invalid.Findings)
	return invalid.Findings
}

func TestEachValidatorStopsThePack(t *testing.T) {
	cases := map[string]struct{ fixture, file, content, rule string }{
		"manifest":     {"ui-only", "plugin.yaml", "id: ui-only\ntheme: {}\ncapabilities: [ui]\n", "K009"},
		"theme":        {"theme", "themes/arctic.theme.json", `{"schema":"c4n4ry"}`, "K010"},
		"theme readme": {"theme", "README.md", "#!/bin/sh\n", "K010"},
		"check decode": {"data-only", "checks/nodes.yaml", "schema: omniview.checks/v1\nc4n4ry: true\n", "K010"},
		"check set": {
			"data-only", "checks/nodes.yaml",
			"schema: omniview.checks/v1\nchecks:\n  - id: other/c4n4ry\n", "K010",
		},
		"visuals": {"data-only", "visuals/icons.json", `{"schema":"c4n4ry"}`, "K010"},
		"agent":   {"data-only", "agent/instructions.md", "#!/bin/sh\n", "K010"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			src := source(t, c.fixture)
			put(t, src.Dir, c.file, c.content)
			findings := refused(t, src)
			require.Equal(t, c.rule, findings[0].Rule)
			require.Equal(t, c.file, findings[0].File)
			for _, finding := range findings {
				require.NotContains(t, finding.Message, "c4n4ry")
			}
		})
	}
}

// K010 says which rule a file breaks, also where the validator's own words could quote the file.
func TestARefusedFileIsToldWithTheRuleItBreaks(t *testing.T) {
	cases := map[string]struct{ fixture, file, content, told string }{
		"theme":        {"theme", "themes/arctic.theme.json", `{"schema":"c4n4ry"}`, "not a theme family"},
		"theme readme": {"theme", "README.md", "#!/bin/sh\n", "not one that a host shows"},
		"visuals":      {"data-only", "visuals/icons.json", `{"schema":"c4n4ry"}`, "not part of a visual pack"},
		"icon":         {"data-only", "icon.svg", "c4n4ry", "not of the kind that its name says"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			src := source(t, c.fixture)
			put(t, src.Dir, c.file, c.content)
			findings := refused(t, src)
			require.Contains(t, findings[0].Message, c.told)
			require.NotContains(t, findings[0].Message, "c4n4ry")
		})
	}
}

func TestADeclaredFileThatIsNotThere(t *testing.T) {
	for name, file := range map[string]string{"check pack": "checks/nodes.yaml", "icon": "icon.svg"} {
		t.Run(name, func(t *testing.T) {
			src := source(t, "data-only")
			require.NoError(t, os.Remove(filepath.Join(src.Dir, filepath.FromSlash(file))))
			findings := refused(t, src)
			require.Equal(t, "K010", findings[0].Rule)
			require.Equal(t, file, findings[0].File)
			require.Contains(t, findings[0].Message, "it is not there")
		})
	}
}

func TestABackendNeedsItsBinaryAndOnlyABackendHasOne(t *testing.T) {
	src := source(t, "backend")
	src.Binary = ""
	_, err := pack.Collect(src)
	require.ErrorContains(t, err, "binary")

	src = source(t, "ui-only")
	put(t, src.Dir, "build/plugin", "x")
	src.Binary = filepath.Join(src.Dir, "build", "plugin")
	_, err = pack.Collect(src)
	require.ErrorContains(t, err, "binary")
}

func TestStampingMovesIdsAndLeavesUnchangedFilesAlone(t *testing.T) {
	_, _, plain := written(t, source(t, "data-only"))
	src := source(t, "data-only")
	src.Version, src.ID = "0.1.0", "data-only"
	_, _, same := written(t, src)
	require.Equal(t, plain, same, "nothing differs, so the source bytes are copied")

	src = source(t, "data-only")
	src.Version, src.ID = "2.0.0", "other"
	collected, err := pack.Collect(src)
	require.NoError(t, err)
	require.Equal(t, "other", collected.Manifest.ID)
	require.Equal(t, "2.0.0", collected.Manifest.Version)
	_, _, moved := written(t, src)
	require.Contains(t, moved["plugin.yaml"].content, "id: other\n")
	require.Contains(t, moved["plugin.yaml"].content, "version: 2.0.0\n")
	require.Contains(t, moved["plugin.yaml"].content, "# A plugin of data and no code.")
	require.Contains(t, moved["checks/nodes.yaml"].content, "id: other/node.not-ready")
	require.Contains(t, moved["checks/nodes.yaml"].content, "id: other/node.drift")
	require.NotContains(t, moved["checks/nodes.yaml"].content, "data-only/")
	require.Contains(t, moved["visuals/icons.json"].content, `"id": "other/icons"`)
	for _, name := range []string{"agent/instructions.md", "visuals/icons/box.svg", "README.md", "icon.svg"} {
		require.Equal(t, plain[name], moved[name], name)
	}
}

// A link in the source tree cannot pull in a file from outside it, and no link is packed, one that stays inside too.
func TestLinksAndPathsOutAreRefused(t *testing.T) {
	link := func(t *testing.T, dir, name string) {
		t.Helper()
		path := filepath.Join(dir, filepath.FromSlash(name))
		outside := filepath.Join(t.TempDir(), "outside")
		require.NoError(t, os.Rename(path, outside))
		require.NoError(t, os.Symlink(outside, path))
	}
	inside := func(t *testing.T, dir, name string) {
		t.Helper()
		path := filepath.Join(dir, filepath.FromSlash(name))
		require.NoError(t, os.Rename(path, path+".real"))
		require.NoError(t, os.Symlink(filepath.Base(path)+".real", path))
	}
	cases := map[string]func(t *testing.T, dir string){
		"a linked manifest":      func(t *testing.T, dir string) { link(t, dir, "plugin.yaml") },
		"a linked pack":          func(t *testing.T, dir string) { link(t, dir, "checks/nodes.yaml") },
		"linked artwork":         func(t *testing.T, dir string) { link(t, dir, "visuals/icons/box.svg") },
		"a linked folder":        func(t *testing.T, dir string) { link(t, dir, "visuals") },
		"a linked agent":         func(t *testing.T, dir string) { link(t, dir, "agent") },
		"a linked readme":        func(t *testing.T, dir string) { link(t, dir, "README.md") },
		"a link inside":          func(t *testing.T, dir string) { inside(t, dir, "checks/nodes.yaml") },
		"a folder linked inside": func(t *testing.T, dir string) { inside(t, dir, "visuals/icons") },
		"an icon outside": func(t *testing.T, dir string) {
			manifest, err := os.ReadFile(filepath.Join(dir, "plugin.yaml"))
			require.NoError(t, err)
			put(t, dir, "plugin.yaml", strings.Replace(string(manifest), "icon.svg", "../icon.svg", 1))
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			src := source(t, "data-only")
			change(t, src.Dir)
			_, err := pack.Collect(src)
			require.Error(t, err)
		})
	}

	src := source(t, "ui-only")
	link(t, src.UIDir, "assets/views.js")
	_, err := pack.Collect(src)
	require.Error(t, err)
}

// The bytes written are the bytes that were checked: a data file is written from the read that was validated, and an
// asset or a binary that changed since it was listed fails the pack.
func TestWrittenBytesAreTheCheckedBytes(t *testing.T) {
	src := source(t, "data-only")
	collected, err := pack.Collect(src)
	require.NoError(t, err)
	checked, err := os.ReadFile(filepath.Join(src.Dir, "checks", "nodes.yaml"))
	require.NoError(t, err)
	put(t, src.Dir, "checks/nodes.yaml", "changed after the check")
	out := filepath.Join(t.TempDir(), "a.tar.gz")
	require.NoError(t, pack.Write(out, collected.Members))
	_, members := read(t, out)
	require.Equal(t, string(checked), members["checks/nodes.yaml"].content)

	for name, file := range map[string]string{"an asset": "ui/assets/views.js", "the binary": "build/plugin"} {
		t.Run(name, func(t *testing.T) {
			built := source(t, "backend")
			listed, refusal := pack.Collect(built)
			require.NoError(t, refusal)
			data, refusal := os.ReadFile(filepath.Join(built.Dir, filepath.FromSlash(file)))
			require.NoError(t, refusal)
			changed := slices.Clone(data)
			changed[0] ^= 1
			put(t, built.Dir, file, string(changed))
			archive := filepath.Join(t.TempDir(), "a.tar.gz")
			require.Error(t, pack.Write(archive, listed.Members))
			require.NoFileExists(t, archive)
		})
	}
}
