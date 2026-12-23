package crash

import (
	"io"
	"time"
)

// File suffixes, exposed to the external tests.
const (
	ExtCrash  = extCrash
	ExtMeta   = extMeta
	ExtMarker = extMarker
	ExtStderr = extStderr
)

// ValidID exposes validID to the external tests.
func ValidID(id string) bool { return validID(id) }

// RunMonitor exposes runMonitor to the external tests.
func RunMonitor(r io.Reader, dir, session string) error { return runMonitor(r, dir, session) }

// MonitorEnv exposes monitorEnv to the external tests.
func MonitorEnv(env []string, dir, session string) []string { return monitorEnv(env, dir, session) }

// PIDAlive exposes pidAlive to the external tests.
func PIDAlive(pid int) bool { return pidAlive(pid) }

// RunMonitorTee exposes runMonitorTee to the external tests.
func RunMonitorTee(crashR, stderrR io.Reader, stderrW io.Writer, dir, session string, grace time.Duration) error {
	return runMonitorTee(crashR, stderrR, stderrW, dir, session, grace)
}

// TailRing exposes tailRing to the external tests.
type TailRing struct{ r *tailRing }

func NewTailRing(n int) *TailRing               { return &TailRing{newTailRing(n)} }
func (t *TailRing) Write(p []byte) (int, error) { return t.r.Write(p) }
func (t *TailRing) Bytes() []byte               { return t.r.Bytes() }
