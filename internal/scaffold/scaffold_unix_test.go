//go:build unix

package scaffold_test

import (
	"os"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/scaffold"
)

// A folder that is made but cannot be opened after it is not left behind: it is not on the list that a rollback reads.
func TestAFolderThatCannotBeOpenedIsNotLeftBehind(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	require.NoError(t, err)
	defer root.Close()
	var limit syscall.Rlimit
	require.NoError(t, syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit))
	defer func() { require.NoError(t, syscall.Setrlimit(syscall.RLIMIT_NOFILE, &limit)) }()

	// No new file can be opened: the folder is made, and the handle on it is refused.
	none := limit
	none.Cur = 0
	c := &scaffold.Creator{Root: root, Before: func(*os.Root, string) {
		require.NoError(t, syscall.Setrlimit(syscall.RLIMIT_NOFILE, &none))
	}}
	require.ErrorIs(t, c.Mkdir("ui"), syscall.EMFILE)
	require.NoError(t, syscall.Setrlimit(syscall.RLIMIT_NOFILE, &limit))
	_, err = root.Lstat("ui")
	require.ErrorIs(t, err, os.ErrNotExist)
}
