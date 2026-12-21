//go:build unix

package eval_test

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/agent/eval"
)

// A reference swapped for a pipe after the load is refused before it is opened for reading: no writer will ever
// come, so a blocking open would hold the run for ever.
func TestReadReferencesDoesNotBlockOnAPipe(t *testing.T) {
	skill, dir, root := loadPack(t)
	memory := filepath.Join(dir, "agent", "skills", "inspect", "references", "memory.md")
	require.NoError(t, os.Remove(memory))
	require.NoError(t, syscall.Mkfifo(memory, 0o600))
	_, err := eval.ReadReferences(root, skill)
	require.EqualError(t, err, "the reference memory.md is not a regular file")
}
