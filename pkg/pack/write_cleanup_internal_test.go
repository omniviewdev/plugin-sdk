package pack

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// Write either leaves its archive and succeeds, or fails and leaves none: a retry is not stopped by what a failed write
// published before its cleanup failed.
func TestAWriteWhoseCleanupFailsLeavesNoArchive(t *testing.T) {
	previous := hardLink
	t.Cleanup(func() { hardLink = previous })
	hardLink = func(from, to string) error {
		if err := os.Link(from, to); err != nil {
			return err
		}
		// The temporary name is now a folder that is not empty, which cannot be removed.
		if err := os.Remove(from); err != nil {
			return err
		}
		return os.MkdirAll(filepath.Join(from, "held"), 0o700)
	}
	dst := filepath.Join(t.TempDir(), "plugin.tar.gz")
	require.Error(t, Write(dst, []Member{NewMember("plugin.yaml", []byte("id: a\n"))}))
	require.NoFileExists(t, dst)
}
