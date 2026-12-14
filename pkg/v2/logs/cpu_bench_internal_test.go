//go:build unix

package logsv2

import (
	"syscall"
	"time"
)

// processCPU is the CPU time the process has used so far, user and system together, which is what a benchmark
// reads before and after its timed loop to say what a line costs in CPU across every goroutine, the garbage
// collector's included. Zero when the system does not say.
func processCPU() time.Duration {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return 0
	}
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
}
