//go:build windows

package machineclass

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

// kernel32Proc loads a kernel32 procedure from the system directory. Detect
// runs once per process, so the DLL handle is not cached.
func kernel32Proc(name string) *windows.LazyProc {
	return windows.NewLazySystemDLL("kernel32.dll").NewProc(name)
}

func totalMemory() (uint64, bool) {
	proc := kernel32Proc("GlobalMemoryStatusEx")
	if proc.Find() != nil {
		return 0, false
	}
	var m memoryStatusEx
	m.Length = uint32(unsafe.Sizeof(m))
	r, _, _ := proc.Call(uintptr(unsafe.Pointer(&m)))
	if r == 0 {
		return 0, false
	}
	return m.TotalPhys, true
}

func osVersion() string {
	v := windows.RtlGetVersion()
	if v == nil {
		return ""
	}
	return fmt.Sprintf("%d.%d", v.MajorVersion, v.MinorVersion)
}

type systemPowerStatus struct {
	ACLineStatus        byte
	BatteryFlag         byte
	BatteryLifePercent  byte
	SystemStatusFlag    byte
	BatteryLifeTime     uint32
	BatteryFullLifeTime uint32
}

func onBattery() bool {
	proc := kernel32Proc("GetSystemPowerStatus")
	if proc.Find() != nil {
		return false
	}
	var s systemPowerStatus
	if r, _, _ := proc.Call(uintptr(unsafe.Pointer(&s))); r == 0 {
		return false
	}
	// ACLineStatus 0 = offline (on battery); SystemStatusFlag 1 = battery saver on.
	return s.ACLineStatus == 0 || s.SystemStatusFlag == 1
}
