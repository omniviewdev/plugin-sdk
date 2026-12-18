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
	"sync"
	"time"
)

// Environment variables used between a process and its crash monitor child.
const (
	EnvMonitor        = "OMNIVIEW_CRASH_MONITOR"
	EnvMonitorDir     = "OMNIVIEW_CRASH_DIR"
	EnvMonitorSession = "OMNIVIEW_CRASH_SESSION"
	// EnvMonitorTee is "1" when the monitor also gets the parent's stderr on
	// an extra descriptor (Options.TeeStderr).
	EnvMonitorTee = "OMNIVIEW_CRASH_TEE"
)

// monitorDrainGrace bounds how long the monitor waits for the stderr pipe to
// close after the crash pipe closed. A child of the crashed process that
// inherited stderr can hold the pipe open.
const monitorDrainGrace = 2 * time.Second

// monitorGCPercent is the GC target of the monitor process.
const monitorGCPercent = 20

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
	// A large host binary runs every package init before main, leaving heap
	// garbage. Collect it more eagerly and return it to the OS so the idle
	// monitor stays small.
	debug.SetGCPercent(monitorGCPercent)
	debug.FreeOSMemory()
	var err error
	if os.Getenv(EnvMonitorTee) == "1" {
		var tee io.Reader
		if tee, err = teeReader(); err == nil {
			err = runMonitorTee(os.Stdin, tee, os.Stderr,
				os.Getenv(EnvMonitorDir), os.Getenv(EnvMonitorSession), monitorDrainGrace)
		}
	} else {
		err = runMonitor(os.Stdin, os.Getenv(EnvMonitorDir), os.Getenv(EnvMonitorSession))
	}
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

// runMonitorTee is runMonitor with a stderr tee: it copies stderrR to stderrW
// as the bytes arrive and keeps the last StderrTailBytes. When crash text
// exists it waits up to grace for stderrR to end, then writes
// <session>.stderr (if not empty) and <session>.crash.
func runMonitorTee(crashR, stderrR io.Reader, stderrW io.Writer, dir, session string, grace time.Duration) error {
	if dir == "" || !validID(session) {
		return errors.New("missing or invalid monitor environment")
	}
	var (
		mu   sync.Mutex
		ring = newTailRing(StderrTailBytes)
		done = make(chan struct{})
	)
	go func() {
		defer close(done)
		teeCopy(stderrR, stderrW, func(p []byte) {
			mu.Lock()
			_, _ = ring.Write(p)
			mu.Unlock()
		})
	}()
	data, err := io.ReadAll(io.LimitReader(crashR, MaxCrashBytes))
	if err == nil {
		_, _ = io.Copy(io.Discard, crashR)
	}
	// Let the copy finish even with no crash text, so a clean shutdown does
	// not lose the last stderr bytes.
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return nil
	}
	mu.Lock()
	tail := ring.Bytes()
	mu.Unlock()
	if len(tail) > 0 {
		if err = writeAtomic(dir, filepath.Join(dir, session+extStderr), tail); err != nil {
			return err
		}
	}
	return writeAtomic(dir, filepath.Join(dir, session+extCrash), data)
}

// teeBufSize is the read size of the stderr copy.
const teeBufSize = 32 << 10

// teeCopy copies r to w until r ends, calling keep with each chunk first. A
// broken w must not stop the drain: the parent would block on a full pipe.
func teeCopy(r io.Reader, w io.Writer, keep func([]byte)) {
	buf := make([]byte, teeBufSize)
	copying := true
	for {
		n, err := r.Read(buf)
		if n > 0 {
			keep(buf[:n])
			if copying {
				_, werr := w.Write(buf[:n])
				copying = werr == nil
			}
		}
		if err != nil {
			return
		}
	}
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
	s := &Session{dir: dir, meta: opts.Meta}
	if err := startMonitorChild(dir, opts, s); err != nil {
		_ = removeSession(dir, opts.SessionID)
		return nil, err
	}
	return s, nil
}

// startMonitorChild starts the monitor process and attaches it to the
// runtime's crash output.
func startMonitorChild(dir string, opts Options, sess *Session) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	// The monitor must outlive any context of the caller (it records the
	// caller's crash), so it gets a background context.
	cmd := exec.CommandContext(context.Background(), exe)
	cmd.Env = monitorEnv(os.Environ(), dir, opts.SessionID)
	// The monitor's own stderr is the original one: it writes the tee there.
	cmd.Stderr = os.Stderr
	var tee *stderrTee
	if opts.TeeStderr {
		if tee, err = newStderrTee(); err != nil {
			return err
		}
	}
	if tee != nil {
		cmd.Env = append(cmd.Env, EnvMonitorTee+"=1")
		cmd.ExtraFiles = []*os.File{tee.childFile()}
	}
	pipe, err := cmd.StdinPipe()
	if err != nil {
		tee.abort()
		return err
	}
	if err = cmd.Start(); err != nil {
		_ = pipe.Close()
		tee.abort()
		return err
	}
	// From here on the pipe is closed on every path (the runtime keeps its
	// own duplicate), and a failure stops and reaps the child.
	fail := func(err error) error {
		_ = pipe.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		debug.SetCrashOutput(nil, debug.CrashOptions{}) //nolint:errcheck // best effort on a failure path.
		tee.restore()
		tee.abort()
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
	if tee != nil {
		sess.tee = tee
		if err = tee.engage(); err != nil {
			sess.tee = nil
			return fail(err)
		}
	}
	// Reap the child in the background so it never lingers as a zombie. When
	// it ends while the session is open, the tee has no reader: put stderr
	// back and fall back to file mode.
	go func() {
		_ = cmd.Wait()
		sess.monitorGone()
	}()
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
		case "GOGC", "GOMEMLIMIT", EnvMonitor, EnvMonitorDir, EnvMonitorSession, EnvMonitorTee:
			continue
		}
		out = append(out, kv)
	}
	return append(out, EnvMonitor+"=1", EnvMonitorDir+"="+dir, EnvMonitorSession+"="+session)
}
