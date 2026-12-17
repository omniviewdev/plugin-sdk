//go:build unix

package crash

import (
	"errors"
	"syscall"
)

// pidAlive reports whether a process with pid exists. EPERM means it exists
// but belongs to someone else. PID reuse can make a dead session look alive;
// it is then collected on a later start.
func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
