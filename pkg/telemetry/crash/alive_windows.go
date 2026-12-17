//go:build windows

package crash

import (
	"math"
	"syscall"
)

const processQueryLimitedInformation = 0x1000
const stillActive = 259

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if pid > math.MaxUint32 {
		return false
	}
	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		return false
	}
	defer func() { _ = syscall.CloseHandle(h) }()
	var code uint32
	if err = syscall.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == stillActive
}
