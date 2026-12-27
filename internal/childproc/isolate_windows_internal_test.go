//go:build windows

package childproc

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/require"
)

const treeRole = "OV_CHILDPROC_TEST_TREE"

// TestProcessTree is not a test: as parent it starts a child that holds its output, and as child it waits.
func TestProcessTree(t *testing.T) {
	switch os.Getenv(treeRole) {
	case "parent":
		child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestProcessTree$")
		child.Env = append(os.Environ(), treeRole+"=child")
		child.Stdout = os.Stdout
		require.NoError(t, child.Start())
		_, _ = os.Stdout.WriteString("started\n")
		_ = child.Wait()
	case "child":
		select {}
	}
}

// What a run starts ends with it: the output closes only when no process of the job holds it.
func TestAKilledDescribeRunTakesItsChildren(t *testing.T) {
	read, write, err := os.Pipe()
	require.NoError(t, err)
	defer read.Close()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestProcessTree$")
	cmd.Env = append(os.Environ(), treeRole+"=parent")
	cmd.Stdout = write
	started, kill := Isolate(cmd)
	require.NoError(t, cmd.Start())
	require.NoError(t, write.Close())
	require.NoError(t, started())
	lines := bufio.NewReader(read)
	for line := ""; line != "started\n"; {
		line, err = lines.ReadString('\n')
		require.NoError(t, err)
	}
	kill()
	_, err = io.Copy(io.Discard, lines)
	require.NoError(t, err)
	_ = cmd.Wait() // Killed.
}
