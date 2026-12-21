package cli_test

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
	"golang.org/x/tools/txtar"

	"github.com/omniviewdev/plugin-sdk/internal/cliexit"
	"github.com/omniviewdev/plugin-sdk/pkg/agent"
	"github.com/omniviewdev/plugin-sdk/pkg/agent/cli"
	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/ident"
)

// example returns the absolute path of a folder of the examples: tests that write into a new folder change the
// working directory.
func example(name string) string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "..", "examples", filepath.FromSlash(name))
}

func exampleMinimal() string { return example("agent/minimal") }

func exampleTheme() string { return example("themes/minimal") }

// execute runs "agent <args>" under a root that renders errors as the ov binary does.
func execute(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	root := &cobra.Command{Use: "ov", SilenceErrors: true, SilenceUsage: true}
	root.SetFlagErrorFunc(cliexit.FlagError)
	root.AddCommand(cli.NewCommand())
	full := append([]string{"agent"}, args...)
	var out, diagnostics bytes.Buffer
	root.SetArgs(full)
	root.SetOut(&out)
	root.SetErr(&diagnostics)
	status := cliexit.Render(full, &out, &diagnostics, root.ExecuteContext(t.Context()))
	return status, out.String(), diagnostics.String()
}

// tree lists every entry under dir by slash path: a folder as its path with a trailing slash and no text, a file as
// its text and a link as "-> target". The folder itself is not listed.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries := map[string]string{}
	require.NoError(t, filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		require.NoError(t, err)
		rel, relErr := filepath.Rel(dir, p)
		require.NoError(t, relErr)
		rel = filepath.ToSlash(rel)
		switch {
		case rel == ".":
		case d.Type()&fs.ModeSymlink != 0:
			target, linkErr := os.Readlink(p)
			require.NoError(t, linkErr)
			entries[rel] = "-> " + target
		case d.IsDir():
			entries[rel+"/"] = ""
		default:
			data, readErr := os.ReadFile(p)
			require.NoError(t, readErr)
			entries[rel] = string(data)
		}
		return nil
	}))
	return entries
}

func writeFile(t *testing.T, name, text string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(name), 0o750))
	require.NoError(t, os.WriteFile(name, []byte(text), 0o600))
}

// copyTree copies the files of src into dst.
func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	for name, text := range tree(t, src) {
		target := filepath.Join(dst, filepath.FromSlash(name))
		if strings.HasPrefix(text, "-> ") {
			t.Fatalf("%s is a link", name)
		}
		if strings.HasSuffix(name, "/") {
			require.NoError(t, os.MkdirAll(target, 0o750))
			continue
		}
		writeFile(t, target, text)
	}
}

// extract writes the files of a txtar archive into dir, except its comment and the files in skip.
func extract(t *testing.T, archivePath, dir string, skip ...string) {
	t.Helper()
	archive, err := txtar.ParseFile(archivePath)
	require.NoError(t, err)
	for _, f := range archive.Files {
		if slices.Contains(skip, f.Name) {
			continue
		}
		name := filepath.Join(dir, filepath.FromSlash(f.Name))
		if mkErr := os.MkdirAll(filepath.Dir(name), 0o750); mkErr != nil {
			t.Skipf("the system cannot hold the file %q: %v", f.Name, mkErr)
		}
		if writeErr := os.WriteFile(name, f.Data, 0o600); writeErr != nil {
			t.Skipf("the system cannot hold the file %q: %v", f.Name, writeErr)
		}
	}
}

func loadManifest(t *testing.T, dir string) config.PluginMeta {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "plugin.yaml"))
	require.NoError(t, err)
	var meta config.PluginMeta
	require.NoError(t, meta.Load(bytes.NewReader(data)))
	return meta
}

func TestNewCreatesAPackThatLintsClean(t *testing.T) {
	work := t.TempDir()
	t.Chdir(work)

	status, out, diagnostics := execute(t, "new", "widgets")
	require.Zero(t, status, diagnostics)
	require.Equal(t, "Created \"widgets\".\n", out)
	require.Empty(t, diagnostics)

	var names []string
	for name := range tree(t, filepath.Join(work, "widgets")) {
		if !strings.HasSuffix(name, "/") {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	require.Equal(t, []string{
		"README.md",
		"agent/instructions.md",
		"agent/prompts/explain_resource.prompt.md",
		"agent/skills/inspect_resource/SKILL.md",
		"agent/skills/inspect_resource/evals/evals.json",
		"agent/skills/inspect_resource/references/notes.md",
		"plugin.yaml",
	}, names)

	meta := loadManifest(t, filepath.Join(work, "widgets"))
	require.Equal(t, "widgets", meta.ID)
	require.Equal(t, []string{"agent"}, meta.Capabilities)
	require.True(t, meta.IsDataOnly())
	pack, found := agent.LoadDir(filepath.Join(work, "widgets"), *meta.Agent, meta.ID)
	require.Empty(t, found, "the scaffold has no finding, not even a warning")
	require.NotEmpty(t, pack.Instructions)
	require.Len(t, pack.Prompts, 1)
	require.Len(t, pack.Skills, 1)
	require.Len(t, pack.Skills[0].References, 1)
	require.NotNil(t, pack.Skills[0].Evals)
	require.Len(t, pack.Skills[0].Evals.Cases, 1)

	status, out, diagnostics = execute(t, "lint", "widgets")
	require.Zero(t, status, diagnostics)
	require.Equal(t, "Agent lint passed.\n", out)
	status, out, diagnostics = execute(t, "lint", "widgets", "--json")
	require.Zero(t, status, diagnostics)
	require.JSONEq(t, `{"findings":[]}`, out)

	t.Chdir(filepath.Join(work, "widgets"))
	status, out, _ = execute(t, "lint")
	require.Zero(t, status)
	require.Equal(t, "Agent lint passed.\n", out)
}

// The committed example is what "ov agent new minimal" writes.
func TestNewWritesTheCommittedExample(t *testing.T) {
	work := t.TempDir()
	t.Chdir(work)
	status, _, diagnostics := execute(t, "new", "minimal")
	require.Zero(t, status, diagnostics)
	require.Equal(t, tree(t, exampleMinimal()), tree(t, filepath.Join(work, "minimal")))
	status, out, diagnostics := execute(t, "lint", exampleMinimal(), "--json")
	require.Zero(t, status, diagnostics)
	require.JSONEq(t, `{"findings":[]}`, out)
}

func TestNewRefusesAnInvalidPluginID(t *testing.T) {
	ids := []string{
		"Widgets", "my_plugin", ".widgets", "widgets-", "a..b", ident.HostPlugin, strings.Repeat("a", 64), "../x", "",
	}
	for _, id := range ids {
		t.Run(id, func(t *testing.T) {
			work := t.TempDir()
			t.Chdir(work)
			status, out, diagnostics := execute(t, "new", id)
			require.Equal(t, 2, status)
			require.Empty(t, out)
			require.Equal(t, "usage: "+ident.CheckPluginID(id).Error()+"\n", diagnostics)
			require.Empty(t, tree(t, work), "nothing is created")
		})
	}
}

func TestNewRefusesAnExistingFolder(t *testing.T) {
	work := t.TempDir()
	t.Chdir(work)
	writeFile(t, filepath.Join(work, "widgets", "keep.txt"), "mine\n")
	before := tree(t, work)
	status, out, diagnostics := execute(t, "new", "widgets")
	require.Equal(t, 5, status)
	require.Empty(t, out)
	require.Equal(t, "agent_new_failed: \"widgets\" already exists\n", diagnostics)
	require.Equal(t, before, tree(t, work))
}

func TestNewUsage(t *testing.T) {
	for _, args := range [][]string{
		{"new"},
		{"new", "a", "b"},
		{"new", "widgets", "--dir", "x"},
		{"new", "--dir", ""},
	} {
		work := t.TempDir()
		t.Chdir(work)
		status, out, _ := execute(t, args...)
		require.Equal(t, 2, status, "%v", args)
		require.Empty(t, out)
		require.Empty(t, tree(t, work), "%v writes nothing", args)
	}
}

const commentedManifest = `# The manifest of Icebound.
id: icebound # the stable id
name: Icebound
version: 0.1.0
description: A small dark theme with a shared palette for editor syntax.
capabilities:
  # one capability so far
  - themes
themes:
  families:
    - themes/icebound.theme.json
`

const commentedManifestWithAgent = `# The manifest of Icebound.
id: icebound # the stable id
name: Icebound
version: 0.1.0
description: A small dark theme with a shared palette for editor syntax.
capabilities:
  # one capability so far
  - themes
  - agent
themes:
  families:
    - themes/icebound.theme.json
agent:
  instructions: agent/instructions.md
  prompts:
    - agent/prompts/explain_resource.prompt.md
  skills:
    - agent/skills/inspect_resource
`

func themePlugin(t *testing.T, manifest string) string {
	t.Helper()
	dir := t.TempDir()
	copyTree(t, exampleTheme(), dir)
	if manifest != "" {
		writeFile(t, filepath.Join(dir, "plugin.yaml"), manifest)
	}
	return dir
}

func TestNewDirAddsTheCapabilityAndKey(t *testing.T) {
	dir := themePlugin(t, commentedManifest)
	before := tree(t, dir)
	status, out, diagnostics := execute(t, "new", "--dir", dir)
	require.Zero(t, status, diagnostics)
	require.Contains(t, out, "Added the agent pack")
	after := tree(t, dir)

	require.Equal(t, commentedManifestWithAgent, after["plugin.yaml"], "comments and key order are kept")
	for name, text := range before {
		if name != "plugin.yaml" {
			require.Equal(t, text, after[name], "%s is untouched", name)
		}
	}
	for name, text := range tree(t, exampleMinimal()) {
		if strings.HasPrefix(name, "agent/") {
			require.Equal(t, text, after[name], name)
		}
	}
	require.NotContains(t, after, "README.md", "--dir adds the agent files and nothing else")
	require.NotContains(t, after, ".plugin.yaml.ov-new")

	meta := loadManifest(t, dir)
	require.Equal(t, []string{"themes", "agent"}, meta.Capabilities)
	require.NotNil(t, meta.Themes)
	status, out, diagnostics = execute(t, "lint", dir, "--json")
	require.Zero(t, status, diagnostics)
	require.JSONEq(t, `{"findings":[]}`, out)
}

func TestNewDirKeepsTheFlowStyleOfTheCapabilities(t *testing.T) {
	dir := themePlugin(t, "id: icebound\nname: Icebound\nversion: 0.1.0\ncapabilities: [themes]\n"+
		"themes:\n  families: [themes/icebound.theme.json]\n")
	status, _, diagnostics := execute(t, "new", "--dir", dir)
	require.Zero(t, status, diagnostics)
	manifest := tree(t, dir)["plugin.yaml"]
	require.Contains(t, manifest, "capabilities: [themes, agent]\n")
	require.Less(t, strings.Index(manifest, "themes:\n"), strings.Index(manifest, "agent:\n"))
	require.Equal(t, []string{"themes", "agent"}, loadManifest(t, dir).Capabilities)
}

func TestNewDirOnAPluginWithoutCapabilities(t *testing.T) {
	dir := themePlugin(t, "id: icebound\nname: Icebound\nversion: 0.1.0\n")
	status, _, diagnostics := execute(t, "new", "--dir", dir)
	require.Zero(t, status, diagnostics)
	require.Equal(t, []string{"agent"}, loadManifest(t, dir).Capabilities)
	status, _, _ = execute(t, "lint", dir)
	require.Zero(t, status)
}

func TestNewDirRefusesAndWritesNothing(t *testing.T) {
	valid := "id: icebound\nname: Icebound\nversion: 0.1.0\ncapabilities: [themes]\n" +
		"themes:\n  families: [themes/icebound.theme.json]\n"
	cases := []struct {
		name    string
		setup   func(t *testing.T, dir string)
		status  int
		code    string
		message string
	}{
		{
			name:   "a manifest that fails the strict decode",
			setup:  func(t *testing.T, dir string) { writeFile(t, filepath.Join(dir, "plugin.yaml"), valid+"bogus: 1\n") },
			status: 1, code: "invalid_manifest",
		},
		{
			name: "a manifest that is not YAML",
			setup: func(t *testing.T, dir string) {
				writeFile(t, filepath.Join(dir, "plugin.yaml"), "id: [\n")
			},
			status: 1, code: "invalid_manifest",
		},
		{
			name: "a manifest with the key",
			setup: func(t *testing.T, dir string) {
				copyTree(t, exampleMinimal(), dir)
			},
			status: 1, code: "agent_declared", message: "plugin.yaml already declares an agent pack",
		},
		{
			name: "a manifest with the capability and no key",
			setup: func(t *testing.T, dir string) {
				writeFile(t, filepath.Join(dir, "plugin.yaml"),
					"id: icebound\nname: Icebound\nversion: 0.1.0\ncapabilities: [agent]\n")
			},
			status: 1, code: "invalid_manifest",
		},
		{
			name: "an agent folder",
			setup: func(t *testing.T, dir string) {
				writeFile(t, filepath.Join(dir, "agent", "notes.md"), "mine\n")
			},
			status: 1, code: "agent_exists", message: "the plugin folder already has an agent entry",
		},
		{
			name: "an agent file",
			setup: func(t *testing.T, dir string) {
				writeFile(t, filepath.Join(dir, "agent"), "mine\n")
			},
			status: 1, code: "agent_exists", message: "the plugin folder already has an agent entry",
		},
		{
			name:   "no manifest",
			setup:  func(t *testing.T, dir string) { require.NoError(t, os.Remove(filepath.Join(dir, "plugin.yaml"))) },
			status: 5, code: "agent_new_failed",
		},
		{
			name: "a manifest that is a folder",
			setup: func(t *testing.T, dir string) {
				require.NoError(t, os.Remove(filepath.Join(dir, "plugin.yaml")))
				require.NoError(t, os.Mkdir(filepath.Join(dir, "plugin.yaml"), 0o750))
			},
			status: 5, code: "agent_new_failed",
		},
		{
			name: "a manifest above the size bound",
			setup: func(t *testing.T, dir string) {
				writeFile(t, filepath.Join(dir, "plugin.yaml"), valid+"# "+strings.Repeat("x", 1<<20)+"\n")
			},
			status: 5, code: "agent_new_failed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := themePlugin(t, valid)
			tc.setup(t, dir)
			before := tree(t, dir)
			status, out, diagnostics := execute(t, "new", "--dir", dir)
			require.Equal(t, tc.status, status, diagnostics)
			require.Empty(t, out)
			require.True(t, strings.HasPrefix(diagnostics, tc.code+": "), diagnostics)
			if tc.message != "" {
				require.Equal(t, tc.code+": "+tc.message+"\n", diagnostics)
			}
			require.Equal(t, before, tree(t, dir), "nothing is written")
		})
	}
}

func TestNewDirRefusesLinksOutsideTheFolder(t *testing.T) {
	valid := "id: icebound\nname: Icebound\nversion: 0.1.0\ncapabilities: [themes]\n" +
		"themes:\n  families: [themes/icebound.theme.json]\n"
	t.Run("agent is a link", func(t *testing.T) {
		dir, outside := themePlugin(t, valid), t.TempDir()
		if err := os.Symlink(outside, filepath.Join(dir, "agent")); err != nil {
			t.Skipf("no symbolic links: %v", err)
		}
		before := tree(t, dir)
		status, out, diagnostics := execute(t, "new", "--dir", dir)
		require.Equal(t, 1, status, diagnostics)
		require.Empty(t, out)
		require.Equal(t, before, tree(t, dir))
		require.Empty(t, tree(t, outside), "nothing is written outside the folder")
	})
	t.Run("plugin.yaml is a link", func(t *testing.T) {
		dir, outside := themePlugin(t, valid), t.TempDir()
		target := filepath.Join(outside, "plugin.yaml")
		writeFile(t, target, valid)
		require.NoError(t, os.Remove(filepath.Join(dir, "plugin.yaml")))
		if err := os.Symlink(target, filepath.Join(dir, "plugin.yaml")); err != nil {
			t.Skipf("no symbolic links: %v", err)
		}
		before, outsideBefore := tree(t, dir), tree(t, outside)
		status, out, _ := execute(t, "new", "--dir", dir)
		require.Equal(t, 5, status)
		require.Empty(t, out)
		require.Equal(t, before, tree(t, dir))
		require.Equal(t, outsideBefore, tree(t, outside))
	})
	// One rule for new and lint: a plugin folder that is a link is refused, with the loader's sentence, so that new
	// never writes what lint cannot read.
	t.Run("the plugin folder is a link", func(t *testing.T) {
		dir := themePlugin(t, valid)
		link := filepath.Join(t.TempDir(), "plugin")
		if err := os.Symlink(dir, link); err != nil {
			t.Skipf("no symbolic links: %v", err)
		}
		before := tree(t, dir)
		status, out, diagnostics := execute(t, "new", "--dir", link)
		require.Equal(t, 1, status, diagnostics)
		require.Empty(t, out)
		require.Equal(t, before, tree(t, dir), "nothing is written")

		// The loader's finding for the same kind of path: a plugin folder that has an agent key.
		packDir := t.TempDir()
		copyTree(t, exampleMinimal(), packDir)
		packLink := filepath.Join(t.TempDir(), "pack")
		require.NoError(t, os.Symlink(packDir, packLink))
		_, lintOut, _ := execute(t, "lint", packLink, "--json")
		var report struct {
			Findings []struct {
				Message string `json:"message"`
			} `json:"findings"`
		}
		require.NoError(t, json.Unmarshal([]byte(lintOut), &report))
		require.Len(t, report.Findings, 1)
		require.Equal(t, "plugin_folder: "+report.Findings[0].Message+"\n", diagnostics)
	})
}

func TestLintGolden(t *testing.T) {
	dir := t.TempDir()
	extract(t, filepath.Join("testdata", "bad.txtar"), dir)

	status, out, diagnostics := execute(t, "lint", dir)
	require.Equal(t, 1, status)
	require.Empty(t, diagnostics)
	golden, err := os.ReadFile(filepath.Join("testdata", "bad.lint.txt"))
	require.NoError(t, err)
	require.Equal(t, string(golden), out)

	status, out, diagnostics = execute(t, "lint", dir, "--json")
	require.Equal(t, 1, status)
	require.Empty(t, diagnostics)
	golden, err = os.ReadFile(filepath.Join("testdata", "bad.lint.json"))
	require.NoError(t, err)
	require.Equal(t, string(golden), out)
}

// Each refusal fixture of the loader gives the findings of its want section, as file:line: rule: message.
func TestLintReportsEveryRefusalFixture(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("..", "testdata", "refuse", "*.txtar"))
	require.NoError(t, err)
	require.NotEmpty(t, paths)
	for _, p := range paths {
		t.Run(strings.TrimSuffix(filepath.Base(p), ".txtar"), func(t *testing.T) {
			archive, parseErr := txtar.ParseFile(p)
			require.NoError(t, parseErr)
			var want []string
			for _, f := range archive.Files {
				if f.Name == "want" {
					want = strings.Split(strings.TrimSpace(string(f.Data)), "\n")
				}
			}
			dir := t.TempDir()
			extract(t, p, dir, "want")
			status, out, diagnostics := execute(t, "lint", dir)
			require.Equal(t, 1, status, "%s%s", out, diagnostics)
			require.Empty(t, diagnostics)
			var got []string
			for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
				parts := strings.SplitN(line, ": ", 3)
				require.Len(t, parts, 3, line)
				require.NotEmpty(t, parts[2], line)
				got = append(got, parts[0]+": "+parts[1])
			}
			var wanted []string
			for _, line := range want {
				file, rule, _ := strings.Cut(line, ": ")
				wanted = append(wanted, file+": "+rule)
			}
			require.Equal(t, wanted, got)
		})
	}
}

func TestLintWarningsAloneExitZero(t *testing.T) {
	dir := t.TempDir()
	copyTree(t, exampleMinimal(), dir)
	skill := filepath.Join(dir, "agent", "skills", "inspect_resource", "SKILL.md")
	data, err := os.ReadFile(skill)
	require.NoError(t, err)
	edited := strings.Replace(string(data), "  list: {op: list, type: \"example:/widgets\"}\n",
		"  list: {op: list, type: \"example:/widgets\"}\n  spare: {op: get, type: \"example:/widgets\"}\n", 1)
	require.NotEqual(t, string(data), edited)
	writeFile(t, skill, edited)

	status, out, diagnostics := execute(t, "lint", dir)
	require.Zero(t, status, diagnostics)
	require.Equal(t, "agent/skills/inspect_resource/SKILL.md:9: unused-use: warning: the body never cites a use\n"+
		"Agent lint passed.\n", out)

	status, out, _ = execute(t, "lint", dir, "--json")
	require.Zero(t, status)
	require.Contains(t, out, `"severity":"warning"`)
}

func TestLintIsAboutTheManifestToo(t *testing.T) {
	t.Run("no manifest", func(t *testing.T) {
		status, out, diagnostics := execute(t, "lint", t.TempDir())
		require.Equal(t, 5, status)
		require.Empty(t, out)
		require.True(t, strings.HasPrefix(diagnostics, "agent_lint_failed: "), diagnostics)
	})
	t.Run("a manifest that fails the strict decode", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "plugin.yaml"), "id: x\nbogus: 1\n")
		status, out, diagnostics := execute(t, "lint", dir)
		require.Equal(t, 1, status)
		require.Empty(t, out)
		require.True(t, strings.HasPrefix(diagnostics, "invalid_manifest: "), diagnostics)
		status, out, _ = execute(t, "lint", dir, "--json")
		require.Equal(t, 1, status)
		require.Contains(t, out, `{"error":{"code":"invalid_manifest","message":"`)
	})
	t.Run("a manifest without the key", func(t *testing.T) {
		dir := themePlugin(t, "")
		status, out, diagnostics := execute(t, "lint", dir)
		require.Equal(t, 1, status)
		require.Empty(t, out)
		require.Equal(t, "no_agent: plugin.yaml declares no agent pack; run ov agent new --dir to add one\n", diagnostics)
	})
	t.Run("two paths", func(t *testing.T) {
		status, _, _ := execute(t, "lint", "a", "b")
		require.Equal(t, 2, status)
	})
}

// A file name and a message never reach the terminal as raw control bytes.
func TestLintEscapesWhatThePackControls(t *testing.T) {
	dir := t.TempDir()
	copyTree(t, exampleMinimal(), dir)
	hostile := "agent/\x1b]0;pwned\x07<b>\u202e.md"
	if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(hostile)), []byte("x\n"), 0o600); err != nil {
		t.Skipf("the system cannot hold the file name: %v", err)
	}
	for _, args := range [][]string{{"lint", dir}, {"lint", dir, "--json"}} {
		status, out, diagnostics := execute(t, args...)
		require.Equal(t, 1, status)
		require.Empty(t, diagnostics)
		require.Contains(t, out, `\x1b`)
		for i := range len(out) {
			require.False(t, (out[i] < ' ' && out[i] != '\n') || out[i] >= 0x7f, "raw byte %#x in %q", out[i], out)
		}
		require.NotContains(t, out, "<b>")
	}
}

func TestLintRefusesALinkedManifest(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	copyTree(t, exampleMinimal(), outside)
	if err := os.Remove(filepath.Join(dir, "plugin.yaml")); err != nil && !os.IsNotExist(err) {
		require.NoError(t, err)
	}
	if err := os.Symlink(filepath.Join(outside, "plugin.yaml"), filepath.Join(dir, "plugin.yaml")); err != nil {
		t.Skipf("no symbolic links: %v", err)
	}
	status, out, _ := execute(t, "lint", dir)
	require.Equal(t, 5, status)
	require.Empty(t, out)
}
