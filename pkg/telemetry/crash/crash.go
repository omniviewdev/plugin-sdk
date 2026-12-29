// Package crash captures Go crashes (unhandled panics and fatal runtime
// errors, which recover cannot catch) for Omniview's host and plugin
// processes, and turns them into scrubbed, fingerprinted reports on the next
// start (contract section 8, telemetry/crashes/).
//
// Capture, two modes:
//
//   - Install(dir, opts): in-process. Calls runtime/debug.SetCrashOutput with a
//     per-session file <dir>/<session>.crash. The runtime writes the crash
//     text there (as well as to stderr) as the process dies. Cheapest option;
//     the default for plugins.
//   - StartMonitor(dir, opts): out-of-process, after the Go standard library
//     example and golang.org/x/telemetry's crashmonitor. The binary re-execs
//     itself with OMNIVIEW_CRASH_MONITOR=1; the child reads the crash text
//     from a pipe passed to SetCrashOutput and persists it. The child can do
//     work after the parent is gone (for example notify a running host). The
//     program must call RunMonitorIfRequested first thing in main.
//
// Both modes write a marker <session>.running (the pid, and in monitor mode
// the monitor's pid on a second line) that Session.Close removes on clean
// shutdown, then a JSON sidecar <session>.json (session id, service, app
// version, start time, os/arch, machine class, pid). The marker comes first so
// a concurrent Collect sees a starting session as running.
//
// Collection: Collect(dir, opts) runs on the next start. A session whose
// marker is still present and whose pid is no longer alive ended uncleanly. If
// it left crash text, the text is parsed into a Report (panic or fatal
// message, the crashed goroutine's frames with file basenames only, other
// goroutines summarised by top frame and count), scrubbed with
// privacy.Scrubber and fingerprinted (hash of the top in-app function names,
// ignoring line numbers, addresses and closure numbering). Without crash
// text it becomes an "unclean_exit" report (SIGKILL, power loss, a native
// crash in the webview). Caps: 20 sessions, 20 MiB, 30 days, oldest first.
//
// Nothing here uploads. The hub previews a report (Report.Preview) and, with
// consent, uploads the JSON without RawScrubbed by default, then Remove()s it.
//
// Runtime gap (observed on Go 1.27.5): for fatal errors (concurrent map
// writes, sync misuse, runtime.throw) the runtime prints "fatal error: <msg>"
// before it marks the thread as dying, so the SetCrashOutput copy starts at
// the goroutine trace and the message reaches only stderr. Parse infers
// Kind "fatal" from the throwing runtime frame, the fingerprint uses the
// throw site instead of the message, and Report.AttachStderrTail fills the
// message from the process's stderr tail when the host has it (plugin stderr
// ring buffer; host stderr redirected to a capped file in packaged builds).
package crash

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/machineclass"
)

// File suffixes inside the crashes directory.
const (
	extCrash  = ".crash"
	extMeta   = ".json"
	extMarker = ".running"
	extStderr = ".stderr"
)

const (
	dirMode  = 0o700
	fileMode = 0o600

	// maxSessionIDLen bounds a session id (it becomes a file name).
	maxSessionIDLen = 64

	// UUIDv4 bit layout (RFC 4122 section 4.4).
	uuidVersionMask    = 0x0f
	uuidVersion4       = 0x40
	uuidVariantMask    = 0x3f
	uuidVariantRFC4122 = 0x80
)

// Meta is the sidecar written at session start.
type Meta struct {
	SessionID  string    `json:"session_id"`
	Service    string    `json:"service"` // omniview | omniview.plugin.<id>
	PluginID   string    `json:"plugin_id,omitempty"`
	AppVersion string    `json:"app_version"`
	Channel    string    `json:"channel,omitempty"`
	Commit     string    `json:"commit,omitempty"`
	StartTime  time.Time `json:"start_time"`
	OS         string    `json:"os"`
	Arch       string    `json:"arch"`
	GoVersion  string    `json:"go_version"`
	CPUClass   string    `json:"cpu_class,omitempty"`
	MemClass   string    `json:"mem_class,omitempty"`
	PerfTier   string    `json:"perf_tier,omitempty"`
	PID        int       `json:"pid"`
	Mode       string    `json:"mode"` // "file" or "monitor"
}

// Options configures Install and StartMonitor. Zero fields are filled in
// (session id, start time, os/arch, machine class).
type Options struct {
	Meta
	// Traceback, if set, is passed to debug.SetTraceback ("all" captures
	// every goroutine; the default "single" captures the crashing one, and
	// fatal errors print all anyway).
	Traceback string
	// TeeStderr routes this process's stderr through the crash monitor
	// (StartMonitor only; Install ignores it). The monitor copies every byte
	// to the original stderr and keeps the last StderrTailBytes (64 KiB) in a
	// ring. When crash output arrives it writes <session>.stderr next to
	// <session>.crash, and Collect uses it to fill a fatal error's message
	// (Report.AttachStderrTail). SIGPIPE is caught, so a dead monitor makes
	// stderr writes fail with EPIPE. If the monitor exits early, the session
	// puts the original stderr back and switches to file mode (a crash file in
	// dir, no stderr tail). Session.Close also restores stderr. Ignored on
	// platforms without file descriptor duplication (Windows and others).
	TeeStderr bool
}

// Session is an installed crash capture for the current process.
type Session struct {
	dir    string
	meta   Meta
	mu     sync.Mutex
	closed bool
	tee    *stderrTee // nil unless Options.TeeStderr is active
}

// monitorGone runs when the crash monitor process has ended. If the session
// is still open and uses the stderr tee, it restores the original stderr and
// switches crash output to a file in the same directory.
func (s *Session) monitorGone() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.tee == nil {
		return
	}
	s.tee.restore()
	s.tee = nil
	if setCrashFile(s.dir, s.meta.SessionID) != nil {
		return
	}
	// The monitor is gone: the marker keeps only our pid.
	_ = writeMarker(s.dir, s.meta.SessionID, s.meta.PID, 0)
}

// ID returns the session id.
func (s *Session) ID() string { return s.meta.SessionID }

// Meta returns the sidecar contents.
func (s *Session) Meta() Meta { return s.meta }

// NewSessionID returns a random UUIDv4 string.
func NewSessionID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = (b[6] & uuidVersionMask) | uuidVersion4
	b[8] = (b[8] & uuidVariantMask) | uuidVariantRFC4122
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func fillMeta(m *Meta, mode string) {
	if m.SessionID == "" {
		m.SessionID = NewSessionID()
	}
	if m.Service == "" {
		m.Service = filepath.Base(os.Args[0])
	}
	if m.StartTime.IsZero() {
		m.StartTime = time.Now().UTC()
	}
	m.OS, m.Arch, m.GoVersion = runtime.GOOS, runtime.GOARCH, runtime.Version()
	if m.CPUClass == "" || m.MemClass == "" || m.PerfTier == "" {
		mi := machineclass.Detect()
		m.CPUClass, m.MemClass, m.PerfTier = mi.CPUClass(), mi.MemClass(), mi.PerfTier()
	}
	m.PID = os.Getpid()
	m.Mode = mode
}

// validID reports whether id is a safe session id: 1 to 64 of [A-Za-z0-9_-].
func validID(id string) bool {
	if id == "" || len(id) > maxSessionIDLen {
		return false
	}
	for _, r := range id {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_'
		if !ok {
			return false
		}
	}
	return true
}

// prepare creates the directory, the marker and the sidecar. On error it
// removes what it wrote.
func prepare(dir string, opts *Options, mode string) error {
	fillMeta(&opts.Meta, mode)
	if !validID(opts.SessionID) {
		return fmt.Errorf("crash: invalid session id %q", opts.SessionID)
	}
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return err
	}
	b, err := json.MarshalIndent(opts.Meta, "", "  ")
	if err != nil {
		return err
	}
	// Marker first: from the moment any file of the session exists, Collect
	// sees a live pid and leaves the session alone.
	if err = writeMarker(dir, opts.SessionID, opts.PID, 0); err != nil {
		return err
	}
	if err = writeAtomic(dir, filepath.Join(dir, opts.SessionID+extMeta), b); err != nil {
		_ = removeSession(dir, opts.SessionID)
		return err
	}
	if opts.Traceback != "" {
		debug.SetTraceback(opts.Traceback)
	}
	return nil
}

// writeMarker writes the running marker: the process's pid and, when
// monitorPID is set, the crash monitor's pid on a second line.
func writeMarker(dir, session string, pid, monitorPID int) error {
	marker := strconv.Itoa(pid) + "\n"
	if monitorPID > 0 {
		marker += strconv.Itoa(monitorPID) + "\n"
	}
	return writeAtomic(dir, filepath.Join(dir, session+extMarker), []byte(marker))
}

// Install enables in-process crash capture into dir for this process. On
// error nothing of the session is left in dir.
func Install(dir string, opts Options) (*Session, error) {
	if err := prepare(dir, &opts, "file"); err != nil {
		return nil, err
	}
	if err := setCrashFile(dir, opts.SessionID); err != nil {
		_ = removeSession(dir, opts.SessionID)
		return nil, err
	}
	return &Session{dir: dir, meta: opts.Meta}, nil
}

// setCrashFile creates the session's crash file and makes it the runtime's
// crash output.
func setCrashFile(dir, session string) error {
	f, err := os.OpenFile(filepath.Join(dir, session+extCrash), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, fileMode)
	if err != nil {
		return err
	}
	defer f.Close() // SetCrashOutput duplicates the descriptor
	return debug.SetCrashOutput(f, debug.CrashOptions{})
}

// Close marks the session as cleanly shut down: crash output is disabled, the
// marker is removed and the empty crash file and sidecar are deleted. Call it
// at the very end of a clean shutdown. Close is idempotent; if the marker
// cannot be removed, Close returns the error and a later Close tries again.
func (s *Session) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	_ = debug.SetCrashOutput(nil, debug.CrashOptions{})
	s.tee.restore()
	s.tee = nil
	base := filepath.Join(s.dir, s.meta.SessionID)
	if err := os.Remove(base + extMarker); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	s.closed = true
	if fi, e := os.Stat(base + extCrash); e != nil || fi.Size() == 0 {
		_ = os.Remove(base + extCrash)
		_ = os.Remove(base + extMeta)
	}
	return nil
}

// writeAtomic writes data to a temp file in dir, fsyncs it and renames it to path.
func writeAtomic(dir, path string, data []byte) error {
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = f.Close()
			_ = os.Remove(tmp) //nolint:gosec // G703: see the Rename below.
		}
	}()
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	// In a crash monitor, dir comes from the environment that the parent
	// process set (StartMonitor); the file name is a validID session id.
	if err = os.Rename(tmp, path); err != nil { //nolint:gosec // G703: the parent process chose dir.
		return err
	}
	ok = true
	return nil
}

// readMarker returns the pids recorded in a marker file: the process's, and
// the crash monitor's (0 if none).
func readMarker(path string) (int, int) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, 0
	}
	lines := strings.Fields(string(b))
	parse := func(i int) int {
		if i >= len(lines) {
			return 0
		}
		n, perr := strconv.Atoi(lines[i])
		if perr != nil || n <= 0 {
			return 0
		}
		return n
	}
	return parse(0), parse(1)
}
