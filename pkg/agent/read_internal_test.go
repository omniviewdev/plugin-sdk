package agent

import (
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
)

// TestReadsAreChargedToTheFolderBound: a read is limited by what is left of
// MaxFolderBytes, and every byte it consumed is charged, even when the read
// is refused.
func TestReadsAreChargedToTheFolderBound(t *testing.T) {
	const name = "agent/instructions.md"
	fsys := fstest.MapFS{name: {Data: []byte(strings.Repeat("a", 100))}}
	info, err := fs.Stat(fsys, name)
	require.NoError(t, err)
	l := loader{fsys: fsys, found: map[string]fs.FileInfo{name: info}}
	l.readBytes = MaxFolderBytes - 10
	_, ok := l.read(name, MaxInstructionsBytes)
	require.False(t, ok)
	require.Equal(t, MaxFolderBytes+1, l.readBytes, "the bound plus one byte was read and charged")
	require.Equal(t, []string{"agent:0: folder-size"}, []string{
		l.c.list[0].File + ":0: " + string(l.c.list[0].Rule),
	})

	_, ok = l.read(name, MaxInstructionsBytes)
	require.False(t, ok)
	require.Equal(t, MaxFolderBytes+1, l.readBytes, "nothing is read once the bound is spent")
}
