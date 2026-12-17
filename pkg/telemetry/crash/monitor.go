package crash

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
)

// Environment variables used between a process and its crash monitor child.
const (
	EnvMonitor        = "OMNIVIEW_CRASH_MONITOR"
	EnvMonitorDir     = "OMNIVIEW_CRASH_DIR"
	EnvMonitorSession = "OMNIVIEW_CRASH_SESSION"
)

// MaxCrashBytes caps how much crash text a monitor stores (the rest is read
// and discarded so the dying parent never blocks on a full pipe).
const MaxCrashBytes = 4 << 20

// RunMonitorIfRequested turns the process into a crash monitor when it was
// started by StartMonitor, and exits when the monitored parent is gone. Call
// it first thing in main, before flags, logging or any goroutine. In a normal
// start it returns immediately.
func RunMonitorIfRequested() {
	if os.Getenv(EnvMonitor) != "1" {
		return
	}
	// Ctrl-C in a terminal signals the whole process group; the monitor must
	// outlive the parent to record its crash.
	signal.Ignore(os.Interrupt)
	err := runMonitor(os.Stdin, os.Getenv(EnvMonitorDir), os.Getenv(EnvMonitorSession))
	if err != nil {
		fmt.Fprintln(os.Stderr, "crash monitor:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

// runMonitor reads crash text from r until EOF and stores it when non-empty.
func runMonitor(r io.Reader, dir, session string) error {
	if dir == "" || !validID(session) {
		return errors.New("missing or invalid monitor environment")
	}
	data, err := io.ReadAll(io.LimitReader(r, MaxCrashBytes))
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, r)
	if len(data) == 0 {
		return nil // parent exited (cleanly or not) without crash output
	}
	return writeAtomic(dir, filepath.Join(dir, session+extCrash), data)
}

// StartMonitor enables out-of-process crash capture: it starts a copy of the
// current executable in monitor mode, connected by a pipe that the runtime
// writes crash output to. The returned Session must be closed on clean
// shutdown (which also lets the monitor exit). The monitor's pid goes into the
// session's marker, so Collect leaves the session alone until the monitor has
// stored the crash text. On error nothing of the session is left in dir and
// no monitor keeps running.
func StartMonitor(dir string, opts Options) (*Session, error) {
	if err := prepare(dir, &opts, "monitor"); err != nil {
		return nil, err
	}
	if err := startMonitorChild(dir, opts); err != nil {
		_ = removeSession(dir, opts.SessionID)
		return nil, err
	}
	return &Session{dir: dir, meta: opts.Meta}, nil
}

// startMonitorChild starts the monitor process and attaches it to the
// runtime's crash output.
func startMonitorChild(dir string, opts Options) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	// The monitor must outlive any context of the caller (it records the
	// caller's crash), so it gets a background context.
	cmd := exec.CommandContext(context.Background(), exe)
	cmd.Env = monitorEnv(os.Environ(), dir, opts.SessionID)
	cmd.Stderr = os.Stderr
	pipe, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		_ = pipe.Close()
		return err
	}
	// From here on the pipe is closed on every path (the runtime keeps its
	// own duplicate), and a failure stops and reaps the child.
	fail := func(err error) error {
		_ = pipe.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	f, ok := pipe.(*os.File)
	if !ok {
		return fail(errors.New("crash: stdin pipe is not a file"))
	}
	if err = writeMarker(dir, opts.SessionID, opts.PID, cmd.Process.Pid); err != nil {
		return fail(err)
	}
	if err = debug.SetCrashOutput(f, debug.CrashOptions{}); err != nil {
		return fail(err)
	}
	_ = pipe.Close()
	// Reap the child in the background so it never lingers as a zombie.
	go func() { _ = cmd.Wait() }()
	return nil
}

// monitorEnv strips settings that would make the monitor child misbehave
// (the stdlib example warns against GOGC and GOMEMLIMIT) and adds ours.
func monitorEnv(env []string, dir, session string) []string {
	const added = 3 // EnvMonitor, EnvMonitorDir, EnvMonitorSession
	out := make([]string, 0, len(env)+added)
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "GOGC", "GOMEMLIMIT", EnvMonitor, EnvMonitorDir, EnvMonitorSession:
			continue
		}
		out = append(out, kv)
	}
	return append(out, EnvMonitor+"=1", EnvMonitorDir+"="+dir, EnvMonitorSession+"="+session)
}
