//go:build unix

package main

import (
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const asOV = "OV_TEST_AS_OV"

// A terminal that is closed ends ov and what ov runs: pnpm is in a session of its own and gets no hangup itself.
func TestAHangupEndsOvAndTheInstall(t *testing.T) {
	if os.Getenv(asOV) != "" {
		os.Args = []string{"ov", "plugin", "new", "notes"}
		main()
		return
	}
	if signal.Ignored(syscall.SIGHUP) {
		t.Skip("the tests run with the hangup ignored")
	}
	bin, work := t.TempDir(), t.TempDir()
	// The stand-in for pnpm starts a program of its own and says which.
	script := []byte("#!/bin/sh\nsleep 60 &\necho $! > \"$STARTED.tmp\"\nmv \"$STARTED.tmp\" \"$STARTED\"\nwait\n")
	require.NoError(t, os.WriteFile(filepath.Join(bin, "pnpm"), script, 0o700))
	started := filepath.Join(bin, "started")

	ov := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestAHangupEndsOvAndTheInstall$")
	ov.Dir = work
	ov.Env = append(os.Environ(), asOV+"=1", "STARTED="+started, "PATH="+bin+":/bin:/usr/bin")
	require.NoError(t, ov.Start())
	var pid int
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(started)
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(data)))
		return err == nil
	}, 20*time.Second, 20*time.Millisecond)
	defer func() { _ = syscall.Kill(pid, syscall.SIGKILL) }()

	require.NoError(t, ov.Process.Signal(syscall.SIGHUP))
	var exited *exec.ExitError
	require.ErrorAs(t, ov.Wait(), &exited)
	require.Equal(t, 5, exited.ExitCode(), "ov ended by the signal, not by its own exit")
	require.Eventually(t, func() bool { return syscall.Kill(pid, 0) != nil }, 10*time.Second, 20*time.Millisecond,
		"what pnpm started is still running")
}
