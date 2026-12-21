//go:build unix

package eval

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The names of the helper mode and of the folder of named pipes, as eval_test.go has them: this test binary is
// the runner command.
const (
	helperEnv = "OV_EVAL_TEST_HELPER"
	fifoEnv   = "OV_EVAL_TEST_FIFOS"
)

// pipes makes the two named pipes of a process-group test. The command's descendant keeps the write end of
// alive open until it dies, so reading alive to its end waits for the death of every process of the group, and
// nothing else. ready tells the test that the descendant is running.
func pipes(t *testing.T) (string, *os.File) {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"alive", "ready"} {
		require.NoError(t, syscall.Mkfifo(filepath.Join(dir, name), 0o600))
	}
	alive, err := os.OpenFile(filepath.Join(dir, "alive"), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	require.NoError(t, err)
	t.Cleanup(func() { alive.Close() })
	t.Setenv(fifoEnv, dir)
	return dir, alive
}

// waitReady blocks until the command has started its descendant.
func waitReady(t *testing.T, dir string) {
	t.Helper()
	ready, err := os.Open(filepath.Join(dir, "ready"))
	require.NoError(t, err)
	_, err = io.ReadAll(ready)
	require.NoError(t, err)
	require.NoError(t, ready.Close())
}

// requireGroupDead blocks until no process of the command's group holds alive. If one did, this test would not end.
func requireGroupDead(t *testing.T, alive *os.File) {
	t.Helper()
	// In blocking mode the read waits for the last writer to close.
	require.NoError(t, syscall.SetNonblock(int(alive.Fd()), false))
	left, err := io.ReadAll(alive)
	require.NoError(t, err)
	require.Empty(t, left)
}

// Cancelling stops the whole group, not only the command: a descendant that holds the pipes cannot hold the run.
func TestRunKillsTheWholeProcessGroupOnCancel(t *testing.T) {
	dir, alive := pipes(t)
	t.Setenv(helperEnv, "hang")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	runner := ExecRunner{Program: os.Args[0], afterStart: func() {
		waitReady(t, dir)
		cancel()
	}}
	answer, err := runner.Run(ctx, Request{Task: TaskAnswer})
	require.Empty(t, answer)
	require.ErrorIs(t, err, context.Canceled)
	requireGroupDead(t, alive)
}

// A command that exits and leaves a descendant holding its standard output does not hold the run, and the
// descendant is stopped.
func TestRunReturnsWhenADescendantKeepsThePipe(t *testing.T) {
	_, alive := pipes(t)
	t.Setenv(helperEnv, "descendant-exit")
	runner := ExecRunner{Program: os.Args[0], waitDelay: time.Millisecond}
	answer, err := runner.Run(t.Context(), Request{Task: TaskAnswer})
	require.NoError(t, err)
	require.Equal(t, "answer", answer)
	requireGroupDead(t, alive)
}

// The total bound stops the group. The test drives the bound through the clock seam, and waits for nothing.
func TestRunStopsAtTheTimeBound(t *testing.T) {
	dir, alive := pipes(t)
	t.Setenv(helperEnv, "hang")
	var fire func()
	var armedFor time.Duration
	runner := ExecRunner{Program: os.Args[0], Timeout: 42 * time.Second,
		afterFunc: func(d time.Duration, f func()) func() {
			armedFor, fire = d, f
			return func() {}
		},
	}
	runner.afterStart = func() {
		waitReady(t, dir)
		fire()
	}
	answer, err := runner.Run(t.Context(), Request{Task: TaskAnswer})
	require.Empty(t, answer)
	require.ErrorIs(t, err, ErrRunnerFailed)
	require.EqualError(t, err, "the runner did not finish within its time bound")
	require.Equal(t, 42*time.Second, armedFor)
	requireGroupDead(t, alive)
}

func TestRunWithNoTimeBoundArmsNoTimer(t *testing.T) {
	t.Setenv(helperEnv, "stdin")
	armed := false
	runner := ExecRunner{Program: os.Args[0], afterFunc: func(time.Duration, func()) func() {
		armed = true
		return func() {}
	}}
	_, err := runner.Run(t.Context(), Request{Task: TaskAnswer})
	require.NoError(t, err)
	require.False(t, armed)
}

// The bound is disarmed when the command ends first.
func TestRunDisarmsTheTimeBound(t *testing.T) {
	t.Setenv(helperEnv, "stdin")
	stopped := false
	runner := ExecRunner{Program: os.Args[0], Timeout: time.Hour, afterFunc: func(time.Duration, func()) func() {
		return func() { stopped = true }
	}}
	_, err := runner.Run(t.Context(), Request{Task: TaskAnswer})
	require.NoError(t, err)
	require.True(t, stopped)
}
