//go:build darwin

package machineclass

import (
	"encoding/binary"
	"syscall"
)

func totalMemory() (uint64, bool) {
	s, err := syscall.Sysctl("hw.memsize")
	if err != nil {
		return 0, false
	}
	// syscall.Sysctl returns the raw value as a string and trims one trailing
	// NUL byte, so re-pad to 8 bytes before decoding the little-endian uint64.
	b := []byte(s)
	for len(b) < 8 {
		b = append(b, 0)
	}
	return binary.LittleEndian.Uint64(b[:8]), true
}

func osVersion() string {
	v, err := syscall.Sysctl("kern.osproductversion")
	if err != nil {
		return ""
	}
	return v
}

// onBattery is not detected on macOS yet (IOKit needs cgo); the UI can set
// Info.LowPower from the low power mode it observes.
func onBattery() bool { return false }
