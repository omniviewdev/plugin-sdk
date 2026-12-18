//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package crash

import (
	"errors"
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

// teeFD is the descriptor number of the monitor's stderr pipe (the first
// ExtraFiles entry).
const teeFD = 3

const stderrFD = 2

// stderrTee is the parent side of the stderr tee: a pipe whose write end
// replaces the process's fd 2, and a saved copy of the original fd 2.
type stderrTee struct {
	r, w *os.File
	mu   sync.Mutex
	// saved is the duplicate of the original fd 2, -1 once released.
	saved   int
	engaged bool
	sigc    chan os.Signal
}

// newStderrTee creates the pipe and saves the original stderr. Nothing is
// redirected until engage.
func newStderrTee() (*stderrTee, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	saved, err := unix.FcntlInt(stderrFD, unix.F_DUPFD_CLOEXEC, teeFD+1)
	if err != nil {
		_ = r.Close()
		_ = w.Close()
		return nil, err
	}
	t := &stderrTee{r: r, w: w, saved: saved, sigc: make(chan os.Signal, 1)}
	// A write to a dead monitor's pipe must fail with EPIPE, not kill us.
	signal.Notify(t.sigc, syscall.SIGPIPE)
	return t, nil
}

// childFile is the read end the monitor child inherits as fd 3.
func (t *stderrTee) childFile() *os.File { return t.r }

// engage points fd 2 at the pipe and closes our extra descriptors.
func (t *stderrTee) engage() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := unix.Dup2(int(t.w.Fd()), stderrFD); err != nil {
		return err
	}
	t.engaged = true
	_ = t.w.Close()
	_ = t.r.Close()
	return nil
}

// abort undoes newStderrTee before engage succeeded.
func (t *stderrTee) abort() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	_ = t.r.Close()
	_ = t.w.Close()
	t.release()
}

// restore puts the original stderr back on fd 2. It is idempotent.
func (t *stderrTee) restore() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.saved < 0 {
		return
	}
	if t.engaged {
		_ = unix.Dup2(t.saved, stderrFD)
		t.engaged = false
	}
	t.release()
}

// release closes the saved descriptor and stops the signal catch. t.mu is held.
func (t *stderrTee) release() {
	if t.saved < 0 {
		return
	}
	_ = unix.Close(t.saved)
	t.saved = -1
	signal.Stop(t.sigc)
}

// teeReader returns the monitor child's end of the stderr pipe.
func teeReader() (io.Reader, error) {
	f := os.NewFile(teeFD, "stderr-tee")
	if f == nil {
		return nil, errors.New("crash monitor: stderr tee descriptor missing")
	}
	return f, nil
}
