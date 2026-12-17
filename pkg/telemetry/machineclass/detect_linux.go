//go:build linux

package machineclass

import (
	"os"
	"path/filepath"
	"strings"
)

func totalMemory() (uint64, bool) { return parseMeminfo(readFile("/proc/meminfo")) }

func osVersion() string { return parseOSRelease(readFile("/etc/os-release")) }

// onBattery reports true when a battery is discharging and no AC adapter is
// online. Desktops without batteries report false.
func onBattery() bool { return onBatteryFrom("/sys/class/power_supply") }

func onBatteryFrom(root string) bool {
	entries, err := os.ReadDir(root)
	if err != nil {
		return false
	}
	discharging, acOnline := false, false
	for _, e := range entries {
		dir := filepath.Join(root, e.Name())
		// Peripheral batteries (a wireless mouse or keyboard) report
		// scope=Device; they say nothing about how the machine is powered.
		if strings.TrimSpace(readFile(filepath.Join(dir, "scope"))) == "Device" {
			continue
		}
		typ := strings.TrimSpace(readFile(filepath.Join(dir, "type")))
		switch typ {
		case "Mains", "USB":
			if strings.TrimSpace(readFile(filepath.Join(dir, "online"))) == "1" {
				acOnline = true
			}
		case "Battery":
			if strings.TrimSpace(readFile(filepath.Join(dir, "status"))) == "Discharging" {
				discharging = true
			}
		}
	}
	return discharging && !acOnline
}

// readFile returns the content of path, or "" when it cannot be read.
func readFile(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}
