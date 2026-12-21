//go:build unix

package agent

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
)

// swappedFS opens other for name, as if name was swapped for it between the
// listing and the open.
type swappedFS struct {
	fs.FS
	name, other string
}

func (s swappedFS) Open(name string) (fs.File, error) {
	if name == s.name {
		return s.FS.Open(s.other)
	}
	return s.FS.Open(name)
}

// TestDiskFilesOpenWithoutBlocking: a pipe with no writer swapped in for a
// declared file is refused at once; an open that blocked would hang the load.
func TestDiskFilesOpenWithoutBlocking(t *testing.T) {
	bundle := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(bundle, "agent"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(bundle, "agent", "instructions.md"), []byte("Widgets.\n"), 0o600))
	require.NoError(t, syscall.Mkfifo(filepath.Join(bundle, "pipe"), 0o600))
	root, err := os.OpenRoot(bundle)
	require.NoError(t, err)
	defer root.Close()

	fsys := swappedFS{FS: rootFS{root: root}, name: "agent/instructions.md", other: "pipe"}
	_, findings := Load(fsys, config.AgentSpec{Instructions: "agent/instructions.md"}, "widgets")
	require.Len(t, findings, 1)
	require.Equal(t, RuleFileType, findings[0].Rule)
}
