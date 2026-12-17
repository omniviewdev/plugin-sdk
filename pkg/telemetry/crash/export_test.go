package crash

import "io"

// File suffixes, exposed to the external tests.
const (
	ExtCrash  = extCrash
	ExtMeta   = extMeta
	ExtMarker = extMarker
)

// ValidID exposes validID to the external tests.
func ValidID(id string) bool { return validID(id) }

// RunMonitor exposes runMonitor to the external tests.
func RunMonitor(r io.Reader, dir, session string) error { return runMonitor(r, dir, session) }

// MonitorEnv exposes monitorEnv to the external tests.
func MonitorEnv(env []string, dir, session string) []string { return monitorEnv(env, dir, session) }

// PIDAlive exposes pidAlive to the external tests.
func PIDAlive(pid int) bool { return pidAlive(pid) }
