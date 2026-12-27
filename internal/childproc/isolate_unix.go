//go:build unix

package childproc

import (
	"os/exec"
	"syscall"
)

// Isolate puts the command in a session of its own, with no controlling terminal, whose process group is killed as one,
// and returns what kills it.
func Isolate(cmd *exec.Cmd) (func() error, func()) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	kill := func() {
		if cmd.Process != nil {
			// The group may have ended already.
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
	}
	cmd.Cancel = func() error {
		kill()
		return nil
	}
	return func() error { return nil }, kill
}
