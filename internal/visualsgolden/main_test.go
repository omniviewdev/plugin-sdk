package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// The generator writes into a checkout that is not its own: a file that is already there is someone's work.
func TestAFileThatIsAlreadyThereIsRefusedAndKept(t *testing.T) {
	name := filepath.Join(t.TempDir(), "zz_visuals_golden_test.go")
	require.NoError(t, os.WriteFile(name, []byte("theirs"), 0o600))

	err := withNewFile(name, []byte("ours"), func() error {
		t.Error("ran over a file that was already there")
		return nil
	})

	require.ErrorIs(t, err, fs.ErrExist)
	content, err := os.ReadFile(name)
	require.NoError(t, err)
	require.Equal(t, "theirs", string(content))
}

func TestTheFileItCreatesIsRemovedAfterwards(t *testing.T) {
	failure := errors.New("the run failed")
	for _, want := range []error{nil, failure} {
		name := filepath.Join(t.TempDir(), "zz_visuals_golden_test.go")
		err := withNewFile(name, []byte("ours"), func() error {
			content, err := os.ReadFile(name)
			require.NoError(t, err)
			require.Equal(t, "ours", string(content))
			return want
		})
		require.ErrorIs(t, err, want)
		require.NoFileExists(t, name)
	}
}
