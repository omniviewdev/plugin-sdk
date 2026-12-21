package cli

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/cliexit"
)

func TestAuthorCommandHelpWithoutNode(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	for _, command := range []string{"new", "lint", "report", "preview", "pack", "import", "export"} {
		t.Run(command, func(t *testing.T) {
			out, diagnostics := runTheme(t, 0, command, "--help")
			require.Empty(t, diagnostics)
			require.Contains(t, out, "Node.js on PATH")
			if command == "lint" {
				require.Contains(t, out, "For a mixed plugin, pass the path to a family file.")
			}
			if command == "import" {
				require.Contains(t, out, "VS Code imports and DTCG imports with --base")
			}
		})
	}
}

func TestScaffoldAndPackFailWithoutNodeBeforeWriting(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("PATH", t.TempDir())
	_, diagnostics := runTheme(t, 5, "new", "sample")
	require.Contains(t, diagnostics, "requires Node.js on PATH")
	require.NoDirExists(t, "sample")

	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "themes"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "themes", "sample.theme.json"), []byte(passingFamily), 0o600))
	manifest := "id: sample\nversion: 0.1.0\ncapabilities: [themes]\nthemes: {families: [themes/sample.theme.json]}\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, manifestName), []byte(manifest), 0o600))
	_, diagnostics = runTheme(t, 5, "pack", dir)
	require.Contains(t, diagnostics, "requires Node.js on PATH")
	require.NoFileExists(t, "sample.tar.gz")
}

func TestLintReportsInvalidRoleInStableOrder(t *testing.T) {
	path := writeFamily(t, `{"schema":"omniview.theme/v1","contract":3,"id":"sample","name":"Sample","variants":[{"id":"night","name":"Night","scheme":"dark","extends":"builtin:void","colors":{"unknown-later":"#FFFFFF","unknown-earlier":"#FFFFFF"}}]}`)
	for range 16 {
		out, diagnostics := runTheme(t, 1, "lint", path)
		require.Empty(t, diagnostics)
		require.Equal(t, 1, strings.Count(out, "\n"), out)
		require.Contains(t, out, `variant "night": unknown color role "unknown-earlier"`)
	}
}

func TestLintRejectsInvalidManifestOnOneLine(t *testing.T) {
	for _, tc := range []struct {
		name, fields, message string
	}{
		{"malformed metadata", "name: [invalid]\ndescription: [invalid]\ncapabilities: [themes]\n", "cannot unmarshal"},
		{"malformed accent", "accent: [invalid]\ncapabilities: [themes]\n", "cannot unmarshal"},
		{"legacy theme", "theme: null\naccent: {}\ncapabilities: [themes]\n", `key "theme" has been renamed to "accent"`},
		{"second document", "capabilities: [themes]\n---\n", "unexpected second YAML document"},
		{"unknown capability", "capabilities: [themes, typoz]\n", "unknown capability"},
		{
			"connection requirement", "capabilities: [themes]\nrequires:\n  connections:\n    - plugin: gcp\n",
			"cannot declare requires.connections",
		},
		{"empty connection requirements", "capabilities: [themes]\nrequires:\n  connections: []\n", "connection requirements must not be empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			manifest := filepath.Join(dir, "plugin.yaml")
			data := "id: sample\n" + tc.fields + "themes:\n  families: [themes/sample.theme.json]\n"
			require.NoError(t, os.WriteFile(manifest, []byte(data), 0o600))
			out, diagnostics := runTheme(t, 1, "lint", dir)
			require.Empty(t, diagnostics)
			require.Equal(t, 1, strings.Count(out, "\n"), "%s", out)
			require.Contains(t, out, "error [schema]")
			require.Contains(t, out, tc.message)
		})
	}
}

func TestReportShowsResolvedRoleOrigins(t *testing.T) {
	requireNode(t)
	path := writeFamily(t, passingFamily)
	out, diagnostics := runTheme(t, 0, "report", path)
	require.Empty(t, diagnostics)
	base, child, found := strings.Cut(out, " / sample / child (dark, normal)\n")
	require.True(t, found, "%s", out)
	require.Contains(t, base, "link #98D8FF: set (palette.frost)")
	require.Contains(t, child, "link #98D8FF: inherited from variant:base (palette.frost)")
	require.Contains(t, child, "data-blue #98D8FF: derived from link")
	require.Contains(t, child, "bg-window #26282C: inherited from builtin:void")
	require.Contains(t, child, "fg-secondary #ADB9C6: set")
}

func TestScaffoldFromFamilyKeepsSharedPalette(t *testing.T) {
	requireNode(t)
	source := writeFamily(t, strings.Replace(passingFamily, `"status-info": "#B4DAFF"`, `"status-info": "{palette.frost}"`, 1))
	t.Chdir(t.TempDir())
	_, diagnostics := runTheme(t, 0, "new", "frosted", "--from", source, "--variants", "dark,light")
	require.Empty(t, diagnostics)
	path := filepath.Join("frosted", "themes", "frosted.theme.json")
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var generated authorFamily
	require.NoError(t, json.Unmarshal(raw, &generated))
	require.Equal(t, "#98D8FF", generated.Palette["frost"])
	generated.Palette["frost"] = "#B4DAFF"
	raw, err = json.Marshal(generated)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, raw, 0o600))
	out, diagnostics := runTheme(t, 0, "report", "frosted")
	require.Empty(t, diagnostics)
	require.Contains(t, out, "link #B4DAFF: set (palette.frost)")
	require.Contains(t, out, "status-info #B4DAFF: set (palette.frost)")
	require.Contains(t, out, " / frosted / light (light, normal)")
}

func TestLintAndPackRejectUnpackableBundles(t *testing.T) {
	for _, tt := range []struct{ name, fields, family, reason string }{
		{"mixed capabilities", "version: 0.1.0\ncapabilities: [themes, visuals]\nvisuals: {packs: [visuals/brand.json]}\n",
			"sample", "must declare only the themes capability"},
		{"missing version", "capabilities: [themes]\n", "sample", "requires a plugin version"},
		{"nonportable filename", "version: 0.1.0\ncapabilities: [themes]\n", "nul", `theme family path "themes/nul.theme.json" is not portable`},
		{"legacy branding", "version: 0.1.0\ncapabilities: [themes]\ntheme: null\naccent: {}\n",
			"sample", `key "theme" has been renamed to "accent"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			manifest := "id: sample\n" + tt.fields + "themes: {families: [themes/" + tt.family + ".theme.json]}\n"
			require.NoError(t, os.WriteFile(filepath.Join(dir, manifestName), []byte(manifest), 0o600))
			require.NoError(t, os.Mkdir(filepath.Join(dir, "themes"), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "themes", "sample.theme.json"), []byte(passingFamily), 0o600))
			requireBundleRejection(t, dir, manifestName, tt.reason)
		})
	}
}

func requireBundleRejection(t *testing.T, dir, file, reason string) {
	t.Helper()
	output := filepath.Join(t.TempDir(), "sample.tar.gz")
	lint, diagnostics := runTheme(t, 1, "lint", dir)
	require.Empty(t, diagnostics)
	stdout, pack := runTheme(t, 1, "pack", dir, "--out", output)
	require.Empty(t, stdout)
	require.Contains(t, lint, filepath.Base(file))
	require.Contains(t, lint, reason)
	require.Equal(t, lint, pack)
	require.NoFileExists(t, output)
}

func TestLintAndPackCheckEveryDeclaredFamily(t *testing.T) {
	requireNode(t)
	dir := t.TempDir()
	themes := filepath.Join(dir, "themes")
	require.NoError(t, os.Mkdir(themes, 0o700))
	manifest := "id: sample\nversion: 0.1.0\ncapabilities: [themes]\nthemes: {families: [themes/missing.theme.json, themes/low-contrast.theme.json]}\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, manifestName), []byte(manifest), 0o600))
	lowContrast := strings.Replace(passingFamily, `"fg-secondary":`, `"fg": "#191A1C", "fg-secondary":`, 1)
	require.NoError(t, os.WriteFile(filepath.Join(themes, "low-contrast.theme.json"), []byte(lowContrast), 0o600))
	out, diagnostics := runTheme(t, 1, "lint", dir)
	require.Empty(t, diagnostics)
	require.Contains(t, out, "missing.theme.json")
	require.Contains(t, out, `low-contrast.theme.json" / base / fg: error [body-text:fg/bg-island@bg-window]`)
	archive := filepath.Join(t.TempDir(), "sample.tar.gz")
	_, diagnostics = runTheme(t, 1, "pack", dir, "--out", archive)
	require.Equal(t, out, diagnostics)
	require.NoFileExists(t, archive)
}

func TestLintAndPackRejectInvalidArchiveText(t *testing.T) {
	dir := t.TempDir()
	manifest := "id: sample\nversion: 0.1.0\ncapabilities: [themes]\nthemes:\n  families: [themes/sample.theme.json]\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "themes"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "themes", "sample.theme.json"), []byte(passingFamily), 0o600))
	for _, tc := range []struct{ name, text, message string }{
		{"README.md", "header\x00text", "expected plain UTF-8 text"},
		{"LICENSE", "\uFEFF \n#!example\n", "script files are not allowed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, os.WriteFile(filepath.Join(dir, tc.name), []byte(tc.text), 0o600))
			requireBundleRejection(t, dir, tc.name, tc.message)
			require.NoError(t, os.Remove(filepath.Join(dir, tc.name)))
		})
	}
}

func TestScaffoldRollbackLeavesExistingFiles(t *testing.T) {
	dir := t.TempDir()
	readme := filepath.Join(dir, "README.md")
	require.NoError(t, os.WriteFile(readme, []byte("a concurrent author's notes"), 0o600))
	folder, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer folder.Close()
	err = writeScaffoldFiles(folder, []archiveMember{
		{name: "themes/sample.theme.json", data: []byte(passingFamily)},
		{name: "README.md", data: []byte("the generated document")},
		{name: "plugin.yaml", data: []byte("id: sample\n")},
	})
	require.ErrorIs(t, err, fs.ErrExist)
	data, err := os.ReadFile(readme)
	require.NoError(t, err)
	require.Equal(t, "a concurrent author's notes", string(data))
	require.NoDirExists(t, filepath.Join(dir, "themes"))
	require.NoFileExists(t, filepath.Join(dir, "plugin.yaml"))
}

func TestLintRejectsLinkedFamilyOutsideBundle(t *testing.T) {
	family := writeFamily(t, passingFamily)
	dir := t.TempDir()
	themesDir := filepath.Join(dir, "themes")
	require.NoError(t, os.Mkdir(themesDir, 0o700))
	if err := os.Symlink(family, filepath.Join(themesDir, "sample.theme.json")); err != nil {
		t.Skipf("cannot create a file link: %v", err)
	}
	manifest := "id: sample\nversion: 0.1.0\ncapabilities: [themes]\nthemes:\n  families: [themes/sample.theme.json]\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0o600))
	out, diagnostics := runTheme(t, 1, "lint", dir)
	require.Empty(t, diagnostics)
	require.Contains(t, out, "must be a regular file")
}

const passingFamily = `{
  "schema": "omniview.theme/v1", "contract": 3, "id": "sample", "name": "Sample",
  "palette": {"frost": "#98D8FF"},
  "variants": [
    {"id": "base", "name": "Base", "scheme": "dark", "extends": "builtin:void",
      "colors": {"fg-secondary": "#98A4B0", "border-control": "#808A98", "link":"{palette.frost}", "status-info": "#B4DAFF"}},
    {"id": "child", "name": "Child", "scheme": "dark", "extends": "variant:base",
      "colors": {"fg-secondary": "#ADB9C6"}}
  ]
}`

func requireNode(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("theme compilation requires Node.js")
	}
}

func writeFamily(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sample.theme.json")
	require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))
	return path
}

func runTheme(t *testing.T, expected int, args ...string) (string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	require.Equal(t, expected, execute(t, args, &stdout, &stderr), "%v: %s\n%s", args, stdout.String(), stderr.String())
	return stdout.String(), stderr.String()
}

// execute runs the theme tree the way ov does: cobra executes it and cliexit renders the error once.
func execute(t *testing.T, args []string, out, diagnostics *bytes.Buffer) int {
	t.Helper()
	root := NewCommand()
	root.CompletionOptions.DisableDefaultCmd = true
	if args == nil {
		args = []string{}
	}
	root.SetArgs(args)
	root.SetOut(out)
	root.SetErr(diagnostics)
	return cliexit.Render(args, out, diagnostics, root.ExecuteContext(t.Context()))
}
