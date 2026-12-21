package cli

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/cliexit"
)

const plainManifest = "id: widgets\nname: Widgets\nversion: 0.1.0\n"

// runNew runs "agent new --dir dir" with the test seam h.
func runNew(t *testing.T, h hooks, dir string) (int, string, string) {
	t.Helper()
	group := &cobra.Command{Use: "agent", SilenceErrors: true, SilenceUsage: true}
	group.AddCommand(newCommand(h))
	root := &cobra.Command{Use: "ov", SilenceErrors: true, SilenceUsage: true}
	root.AddCommand(group)
	args := []string{"agent", "new", "--dir", dir}
	var out, diagnostics bytes.Buffer
	root.SetArgs(args)
	root.SetOut(&out)
	root.SetErr(&diagnostics)
	status := cliexit.Render(args, &out, &diagnostics, root.ExecuteContext(t.Context()))
	return status, out.String(), diagnostics.String()
}

func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries := map[string]string{}
	require.NoError(t, filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		require.NoError(t, err)
		rel, relErr := filepath.Rel(dir, p)
		require.NoError(t, relErr)
		switch {
		case rel == ".":
		case d.IsDir():
			entries[filepath.ToSlash(rel)+"/"] = ""
		default:
			data, readErr := os.ReadFile(p)
			require.NoError(t, readErr)
			entries[filepath.ToSlash(rel)] = string(data)
		}
		return nil
	}))
	return entries
}

func pluginFolder(t *testing.T, manifest string) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0o600))
	return dir
}

// writeInRoot creates name in root with text. It is the other creator of a race.
func writeInRoot(t *testing.T, root *os.Root, name, text string) {
	t.Helper()
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	require.NoError(t, err)
	_, err = file.WriteString(text)
	require.NoError(t, err)
	require.NoError(t, file.Close())
}

// Another creator wins the agent folder between the check and the Mkdir: ov refuses and never deletes it.
func TestNewDirNeverDeletesAnAgentFolderAnotherCreatorMade(t *testing.T) {
	dir := pluginFolder(t, plainManifest)
	status, out, diagnostics := runNew(t, hooks{beforeCreate: func(root *os.Root, name string) {
		if name == "agent" {
			require.NoError(t, root.Mkdir("agent", 0o750))
			writeInRoot(t, root, "agent/theirs.md", "theirs\n")
		}
	}}, dir)
	require.Equal(t, 1, status, diagnostics)
	require.Empty(t, out)
	require.Equal(t, "agent_exists: the plugin folder already has an agent entry\n", diagnostics)
	require.Equal(t, map[string]string{
		"plugin.yaml":     plainManifest,
		"agent/":          "",
		"agent/theirs.md": "theirs\n",
	}, snapshot(t, dir))
}

// A rollback removes what this run created, and a folder only when it is empty.
func TestNewDirRollbackKeepsAFileAnotherCreatorMade(t *testing.T) {
	dir := pluginFolder(t, plainManifest)
	status, out, diagnostics := runNew(t, hooks{beforeCreate: func(root *os.Root, name string) {
		if name == "agent/instructions.md" {
			writeInRoot(t, root, name, "theirs\n")
		}
	}}, dir)
	require.Equal(t, 5, status, diagnostics)
	require.Empty(t, out)
	require.Equal(t, map[string]string{
		"plugin.yaml":           plainManifest,
		"agent/":                "",
		"agent/instructions.md": "theirs\n",
	}, snapshot(t, dir))
}

// A rollback that finds nothing of another creator leaves nothing of ov's own.
func TestNewDirRollbackRemovesEverythingItCreated(t *testing.T) {
	dir := pluginFolder(t, plainManifest)
	status, _, diagnostics := runNew(t, hooks{beforeCreate: func(root *os.Root, name string) {
		if name == "agent/skills/inspect_resource/SKILL.md" {
			// A folder in the way of the file makes its create fail, late in the walk.
			require.NoError(t, root.Mkdir(name, 0o750))
		}
	}}, dir)
	require.Equal(t, 5, status, diagnostics)
	require.Equal(t, map[string]string{
		"plugin.yaml":                    plainManifest,
		"agent/":                         "",
		"agent/skills/":                  "",
		"agent/skills/inspect_resource/": "",
		"agent/skills/inspect_resource/SKILL.md/": "",
	}, snapshot(t, dir), "only the folder of the other creator and the folders that hold it stay")
}

// A file of the author's with the name of ov's temporary file is not touched, and ov takes another name.
func TestNewDirNeverReplacesOrDeletesAnAuthorsTemporaryName(t *testing.T) {
	dir := pluginFolder(t, plainManifest)
	var taken []string
	status, _, diagnostics := runNew(t, hooks{beforeCreate: func(root *os.Root, name string) {
		if strings.HasPrefix(name, ".plugin.yaml.") && len(taken) == 0 {
			taken = append(taken, name)
			writeInRoot(t, root, name, "mine\n")
		}
	}}, dir)
	require.Zero(t, status, diagnostics)
	require.Len(t, taken, 1)
	after := snapshot(t, dir)
	require.Equal(t, "mine\n", after[taken[0]])
	require.Contains(t, after["plugin.yaml"], "agent:\n")
	for name := range after {
		if strings.HasPrefix(name, ".plugin.yaml.") {
			require.Equal(t, taken[0], name, "ov leaves no temporary file of its own")
		}
	}
}

func TestNewDirRefusesAManifestThatWouldExceedTheReadBound(t *testing.T) {
	manifest := plainManifest + "# " + strings.Repeat("x", maxManifestBytes-len(plainManifest)-2-20) + "\n"
	require.Less(t, len(manifest), maxManifestBytes)
	dir := pluginFolder(t, manifest)
	before := snapshot(t, dir)
	status, out, diagnostics := runNew(t, hooks{}, dir)
	require.Equal(t, 5, status, diagnostics)
	require.Empty(t, out)
	require.True(t, strings.HasPrefix(diagnostics, "agent_new_failed: plugin.yaml would be larger than"), diagnostics)
	require.Equal(t, before, snapshot(t, dir), "nothing is written")
}

// Rollback acts on what it created, not on a name: a file that someone else put at the name is left alone.
func TestNewDirRollbackSkipsAnEntryThatWasReplaced(t *testing.T) {
	dir := pluginFolder(t, plainManifest)
	status, _, diagnostics := runNew(t, hooks{beforeCreate: func(root *os.Root, name string) {
		if name == "agent/skills/inspect_resource/SKILL.md" {
			// The replacement is made before the old file goes, so it is not given the old file's inode.
			writeInRoot(t, root, "agent/swap.tmp", "theirs\n")
			require.NoError(t, root.Rename("agent/swap.tmp", "agent/instructions.md"))
			// A folder at the name of the next file makes its create fail.
			require.NoError(t, root.Mkdir(name, 0o750))
		}
	}}, dir)
	require.Equal(t, 5, status, diagnostics)
	require.Equal(t, map[string]string{
		"plugin.yaml":                    plainManifest,
		"agent/":                         "",
		"agent/instructions.md":          "theirs\n",
		"agent/skills/":                  "",
		"agent/skills/inspect_resource/": "",
		"agent/skills/inspect_resource/SKILL.md/": "",
	}, snapshot(t, dir))
}

// The new plugin folder of "new <id>" is removed only if it is still the folder this run made.
func TestNewRollbackSkipsAPluginFolderThatWasReplaced(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows does not move a folder that is open")
	}
	work := t.TempDir()
	t.Chdir(work)
	group := &cobra.Command{Use: "agent", SilenceErrors: true, SilenceUsage: true}
	group.AddCommand(newCommand(hooks{beforeCreate: func(root *os.Root, name string) {
		if name == "agent/skills/inspect_resource/SKILL.md" {
			require.NoError(t, os.Rename(filepath.Join(work, "widgets"), filepath.Join(work, "moved")))
			require.NoError(t, os.Mkdir(filepath.Join(work, "widgets"), 0o750))
			require.NoError(t, os.WriteFile(filepath.Join(work, "widgets", "theirs.txt"), []byte("theirs\n"), 0o600))
			require.NoError(t, root.Mkdir(name, 0o750))
		}
	}}))
	root := &cobra.Command{Use: "ov", SilenceErrors: true, SilenceUsage: true}
	root.AddCommand(group)
	root.SetArgs([]string{"agent", "new", "widgets"})
	root.SetOut(&bytes.Buffer{})
	root.SetErr(&bytes.Buffer{})
	var failure *cliexit.Error
	require.ErrorAs(t, root.ExecuteContext(t.Context()), &failure)
	require.Equal(t, cliexit.StatusFailure, failure.Status)
	require.Equal(t, map[string]string{"theirs.txt": "theirs\n"}, snapshot(t, filepath.Join(work, "widgets")))
}

// What ov writes into is the folder it opened, and it checks that this is the folder at the path.
func TestNewDirRefusesAFolderSwappedAfterItWasOpened(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows does not move a folder that is open")
	}
	dir := pluginFolder(t, plainManifest)
	moved := dir + ".moved"
	status, out, diagnostics := runNew(t, hooks{afterOpenFolder: func() {
		require.NoError(t, os.Rename(dir, moved))
		require.NoError(t, os.Mkdir(dir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(plainManifest), 0o600))
	}}, dir)
	require.Equal(t, 5, status, diagnostics)
	require.Empty(t, out)
	require.Equal(t, "agent_new_failed: the plugin folder changed while it was opened\n", diagnostics)
	require.Equal(t, map[string]string{"plugin.yaml": plainManifest}, snapshot(t, dir))
	require.Equal(t, map[string]string{"plugin.yaml": plainManifest}, snapshot(t, moved))
}

// A manifest edited after ov read it is never overwritten.
func TestNewDirRefusesAManifestEditedAfterItWasRead(t *testing.T) {
	dir := pluginFolder(t, plainManifest)
	edited := plainManifest + "# edited by the author\n"
	status, out, diagnostics := runNew(t, hooks{beforeCreate: func(root *os.Root, name string) {
		if strings.HasPrefix(name, ".plugin.yaml.") {
			file, err := root.OpenFile("plugin.yaml", os.O_WRONLY|os.O_TRUNC, 0)
			require.NoError(t, err)
			_, err = file.WriteString(edited)
			require.NoError(t, err)
			require.NoError(t, file.Close())
		}
	}}, dir)
	require.Equal(t, 5, status, diagnostics)
	require.Empty(t, out)
	require.Equal(t, "manifest_changed: plugin.yaml changed while ov worked; nothing was written\n", diagnostics)
	require.Equal(t, map[string]string{"plugin.yaml": edited}, snapshot(t, dir), "no agent folder, no temporary file")
}

func TestNewDirKeepsTheModeOfTheManifest(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows has no file mode bits")
	}
	dir := pluginFolder(t, plainManifest)
	require.NoError(t, os.Chmod(filepath.Join(dir, "plugin.yaml"), 0o666))
	status, _, diagnostics := runNew(t, hooks{}, dir)
	require.Zero(t, status, diagnostics)
	info, err := os.Stat(filepath.Join(dir, "plugin.yaml"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o666), info.Mode().Perm(), "the process umask does not strip the mode")
}
