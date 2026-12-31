package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/cliexit"
)

func runNew(t *testing.T, h newHooks, args ...string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	cmd := newCommand(h)
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	cmd.SetArgs(args)
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	status := cliexit.Render(args, &out, &out, cmd.ExecuteContext(t.Context()))
	return status, out.String()
}

// A write that fails in the middle leaves nothing of ov's and all of the other's.
func TestNewTakesBackOnlyWhatItMade(t *testing.T) {
	// Another creator puts its file where ov is about to write one.
	theirs := newHooks{beforeCreate: func(root *os.Root, name string) {
		if name != "ui/src/page.tsx" {
			return
		}
		require.NoError(t, root.WriteFile(name, []byte("theirs"), 0o600))
	}}

	t.Run("a folder that ov made", func(t *testing.T) {
		t.Chdir(t.TempDir())
		status, said := runNew(t, theirs, "notes", "--no-install")
		require.Equal(t, 5, status, said)
		data, err := os.ReadFile("notes/ui/src/page.tsx")
		require.NoError(t, err)
		require.Equal(t, "theirs", string(data))
		var left []string
		require.NoError(t, filepath.Walk("notes", func(p string, _ os.FileInfo, err error) error {
			left = append(left, filepath.ToSlash(p))
			return err
		}))
		require.Equal(t, []string{"notes", "notes/ui", "notes/ui/src", "notes/ui/src/page.tsx"}, left)
	})

	t.Run("a folder that was there", func(t *testing.T) {
		t.Chdir(t.TempDir())
		require.NoError(t, os.WriteFile("LICENSE", []byte("mine"), 0o600))
		// The last file, the manifest, is the one that cannot be written.
		status, said := runNew(t, newHooks{beforeCreate: func(root *os.Root, name string) {
			if name == "plugin.yaml" {
				require.NoError(t, root.Mkdir(name, 0o700))
			}
		}}, "notes", "--dir", ".", "--no-install")
		require.Equal(t, 5, status, said)
		entries, err := os.ReadDir(".")
		require.NoError(t, err)
		require.Len(t, entries, 2)
		require.Equal(t, []string{"LICENSE", "plugin.yaml"}, []string{entries[0].Name(), entries[1].Name()})
		require.True(t, entries[1].IsDir())
	})
}

// An install that hangs is ended with what it started, and the files stay.
func TestNewEndsAnInstallThatHangs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in for pnpm is a shell script")
	}
	bin := t.TempDir()
	script := []byte("#!/bin/sh\nsleep 60 &\necho waiting\nwait\n")
	require.NoError(t, os.WriteFile(filepath.Join(bin, "pnpm"), script, 0o700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/bin"+string(os.PathListSeparator)+"/usr/bin")
	t.Chdir(t.TempDir())

	started := time.Now()
	status, said := runNew(t, newHooks{deadline: 500 * time.Millisecond}, "notes")
	require.Equal(t, 5, status, said)
	require.Less(t, time.Since(started), 30*time.Second, "the grandchild held the output")
	require.Contains(t, said, "did not end within 500ms")
	require.Contains(t, said, "waiting")
	require.FileExists(t, "notes/plugin.yaml")
}

func TestMinVersionIsAskedOnlyOfAStableRelease(t *testing.T) {
	manifest := []byte("id: a1\nname: A\n# exports:\n#   connections:\n")
	for _, pin := range []string{"0.0.0-nightly.20261226.180.1", "0.37.0-rc.1", "0.36.0", "latest"} {
		require.Equal(t, manifest, withMinVersion(manifest, pin), pin)
	}
	// The key is added and the template's comments stay.
	require.Equal(t, string(manifest)+"min_ide_version: 0.37.1\n", string(withMinVersion(manifest, "0.37.1")))
}
