//go:build !linux && !darwin && !windows

package machineclass

func totalMemory() (uint64, bool) { return 0, false }
func osVersion() string           { return "" }
func onBattery() bool             { return false }
