//go:build unix

package eval

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// processGroup stops a command and everything it started. The command is the leader of a group of its own.
type processGroup struct{ cmd *exec.Cmd }

// newProcessGroup puts cmd in a new process group, and makes the cancel of its context kill the group.
func newProcessGroup(cmd *exec.Cmd) *processGroup {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	g := &processGroup{cmd: cmd}
	cmd.Cancel = g.kill
	return g
}

// started is called once the command runs.
func (g *processGroup) started() error { return nil }

// kill kills every process of the group.
func (g *processGroup) kill() error {
	if g.cmd.Process == nil {
		return os.ErrProcessDone
	}
	err := syscall.Kill(-g.cmd.Process.Pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}

// close releases what the group holds.
func (g *processGroup) close() {}
