//go:build !unix && !windows

package crash

// pidAlive cannot check liveness here; assume dead so reports are collected.
func pidAlive(pid int) bool { return false }
