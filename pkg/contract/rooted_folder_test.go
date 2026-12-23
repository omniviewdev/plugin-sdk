package contract_test

import (
	"io/fs"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// A file that is not there says so, so that a search through folders goes on to the next.
func TestARootedFolderSaysThatAFileIsNotThere(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	require.NoError(t, err)
	defer root.Close()
	_, err = contract.RootedFolder(root).Open("missing.json")
	require.ErrorIs(t, err, fs.ErrNotExist)
}
