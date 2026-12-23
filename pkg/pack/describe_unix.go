//go:build unix

package pack

import (
	"os/exec"
	"syscall"
)

// isolate puts the command in a process group of its own, which is killed as one, and returns what kills it.
func isolate(cmd *exec.Cmd) func() {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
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
	return kill
}
