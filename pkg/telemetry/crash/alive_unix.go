//go:build unix

package crash

import (
	"errors"
	"math"
	"syscall"
)

// pidAlive reports whether a process with pid exists. EPERM means it exists
// but belongs to someone else. PID reuse can make a dead session look alive;
// it is then collected on a later start.
func pidAlive(pid int) bool {
	// kill(2) takes a 32-bit pid_t; a larger value would be truncated to
	// some other process (or to a process group).
	if pid <= 0 || pid > math.MaxInt32 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
