// Package flight wraps Go's execution-trace flight recorder
// (runtime/trace.FlightRecorder, Go 1.25+) for Omniview: keep the last few
// seconds of execution trace in memory, and write a snapshot into a capped
// directory (contract section 8, telemetry/flight/: 10 files, 100 MiB,
// 7 days) when something goes wrong: a stall, a slow operation, or the user
// pressing "Report slowness".
//
// StallDetector watches a heartbeat channel fed by the loop being monitored
// (the Wails main thread, the webview ping, a plugin's event loop) and
// snapshots when a beat is late by more than a threshold (contract: 250 ms,
// metric omniview.stall.count).
//
// Snapshots are local. They contain goroutine and function names, not
// arguments, but they are large (MBs) and stay out of automatic upload; an
// issue bundle may include one after the user reviews it.
package flight

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime/trace"
	"sort"
	"strings"
	"sync"
	"time"
)

// Errors.
var (
	ErrRateLimited = errors.New("flight: snapshot rate limited")
	ErrNotRunning  = errors.New("flight: recorder not running")
	ErrBusy        = errors.New("flight: snapshot already in progress")
	ErrTooLarge    = errors.New("flight: snapshot larger than MaxTotal")
	ErrInterval    = errors.New("flight: heartbeat interval must be positive")
	// ErrSnapshotPending is the Err of a stall whose end was reported while
	// its snapshot was still being written (the detector was shut down).
	ErrSnapshotPending = errors.New("flight: snapshot still in progress")
)

// Config configures a Recorder. Zero fields take the defaults.
type Config struct {
	// MinAge is how much recent history to keep (default 10 s; the Go team
	// suggests about twice the window of interest).
	MinAge time.Duration
	// MaxBytes bounds the in-memory window (default 8 MiB). Takes precedence
	// over MinAge.
	MaxBytes uint64
	// MinInterval rate-limits snapshots (default 1 minute).
	MinInterval time.Duration
	// Directory caps (defaults 10 files, 100 MiB, 7 days).
	MaxFiles int
	MaxTotal int64
	MaxAge   time.Duration
	// Now is the clock (tests).
	Now func() time.Time
}

// Config defaults (contract section 8).
const (
	DefaultMinAge      = 10 * time.Second
	DefaultMaxBytes    = 8 << 20
	DefaultMinInterval = time.Minute
	DefaultMaxFiles    = 10
	DefaultMaxTotal    = 100 << 20
	DefaultMaxAge      = 7 * 24 * time.Hour

	// maxReasonLen caps the reason part of a snapshot name.
	maxReasonLen = 32
	// maxNameTries bounds the search for a free snapshot name.
	maxNameTries = 100
	// staleTempAge is when an abandoned temp file is removed.
	staleTempAge = time.Hour
	dirMode      = 0o700
	tmpPrefix    = ".tmp-"
)

func (c *Config) defaults() {
	if c.MinAge <= 0 {
		c.MinAge = DefaultMinAge
	}
	if c.MaxBytes == 0 {
		c.MaxBytes = DefaultMaxBytes
	}
	if c.MinInterval <= 0 {
		c.MinInterval = DefaultMinInterval
	}
	if c.MaxFiles <= 0 {
		c.MaxFiles = DefaultMaxFiles
	}
	if c.MaxTotal <= 0 {
		c.MaxTotal = DefaultMaxTotal
	}
	if c.MaxAge <= 0 {
		c.MaxAge = DefaultMaxAge
	}
	if c.Now == nil {
		c.Now = time.Now
	}
}

// Recorder is a running flight recorder bound to a snapshot directory. Only
// one flight recorder may run per process (a runtime restriction).
type Recorder struct {
	dir string
	cfg Config
	fr  *trace.FlightRecorder
	// frMu guards the runtime recorder: Snapshot holds it shared while it
	// writes the window, Stop holds it exclusively, so Stop waits for a
	// snapshot in progress.
	frMu sync.RWMutex
	// mu guards last and busy, and serialises changes to the directory.
	mu   sync.Mutex
	last time.Time
	busy bool
}

// Start applies the directory caps to dir (creating it) and starts the
// flight recorder. It fails, without starting, when the caps cannot be
// applied.
func Start(dir string, cfg Config) (*Recorder, error) {
	cfg.defaults()
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return nil, err
	}
	r := &Recorder{dir: dir, cfg: cfg}
	r.mu.Lock()
	err := r.enforceLocked("")
	r.mu.Unlock()
	if err != nil {
		return nil, err
	}
	fr := trace.NewFlightRecorder(trace.FlightRecorderConfig{MinAge: cfg.MinAge, MaxBytes: cfg.MaxBytes})
	if err = fr.Start(); err != nil {
		return nil, err
	}
	r.fr = fr
	return r, nil
}

// Stop stops recording, after a snapshot in progress has been written.
// Snapshots already written stay.
func (r *Recorder) Stop() {
	r.frMu.Lock()
	defer r.frMu.Unlock()
	if r.fr.Enabled() {
		r.fr.Stop()
	}
}

// Enabled reports whether the recorder is running.
func (r *Recorder) Enabled() bool {
	r.frMu.RLock()
	defer r.frMu.RUnlock()
	return r.fr.Enabled()
}

var reasonRe = regexp.MustCompile(`[^a-z0-9_-]+`)

// Snapshot writes the current window to <dir>/flight-<utc time>-<reason>.trace
// (atomically, never replacing an earlier snapshot) and returns the path. At
// most one snapshot per MinInterval; calls inside the interval return
// ErrRateLimited. The reason is reduced to [a-z0-9_-] and 32 characters. A
// window larger than MaxTotal is discarded with ErrTooLarge. If the directory
// caps cannot be applied afterwards, the snapshot is kept and its path is
// returned together with the error.
func (r *Recorder) Snapshot(reason string) (string, error) {
	r.frMu.RLock()
	defer r.frMu.RUnlock()
	if !r.fr.Enabled() {
		return "", ErrNotRunning
	}
	now, err := r.begin()
	if err != nil {
		return "", err
	}
	tmp, size, err := r.writeTemp()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.busy = false
	if err != nil {
		return "", err
	}
	if size > r.cfg.MaxTotal {
		_ = os.Remove(tmp)
		return "", ErrTooLarge
	}
	path, err := r.publishLocked(tmp, now, sanitizeReason(reason))
	if err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	_ = os.Chtimes(path, now, now)
	if err = r.enforceLocked(path); err != nil {
		return path, err
	}
	return path, nil
}

// begin applies the rate limit and marks a snapshot as in progress.
func (r *Recorder) begin() (time.Time, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.busy {
		return time.Time{}, ErrBusy
	}
	now := r.cfg.Now()
	if !r.last.IsZero() && now.Sub(r.last) < r.cfg.MinInterval {
		return time.Time{}, ErrRateLimited
	}
	r.last, r.busy = now, true
	return now, nil
}

// sanitizeReason reduces reason to [a-z0-9_-] and maxReasonLen characters.
func sanitizeReason(reason string) string {
	reason = reasonRe.ReplaceAllString(strings.ToLower(reason), "_")
	if len(reason) > maxReasonLen {
		reason = reason[:maxReasonLen]
	}
	if reason == "" {
		reason = "manual"
	}
	return reason
}

// writeTemp writes the recorder's window to a new temp file in the directory
// and returns its name and size.
func (r *Recorder) writeTemp() (string, int64, error) {
	f, err := os.CreateTemp(r.dir, tmpPrefix+"*")
	if err != nil {
		return "", 0, err
	}
	tmp := f.Name()
	n, err := r.fr.WriteTo(f)
	if err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return "", 0, err
	}
	if err = f.Close(); err != nil {
		_ = os.Remove(tmp)
		return "", 0, err
	}
	return tmp, n, nil
}

// publishLocked renames tmp to the first free snapshot name for now and reason.
func (r *Recorder) publishLocked(tmp string, now time.Time, reason string) (string, error) {
	base := fmt.Sprintf("flight-%s-%s", now.UTC().Format("20060102T150405.000Z"), reason)
	for i := 1; i <= maxNameTries; i++ {
		name := base + ".trace"
		if i > 1 {
			name = fmt.Sprintf("%s-%d.trace", base, i)
		}
		path := filepath.Join(r.dir, name)
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			continue // taken (or unreadable): never replace it
		}
		if err := os.Rename(tmp, path); err != nil {
			return "", err
		}
		return path, nil
	}
	return "", fmt.Errorf("flight: no free snapshot name for %s", base)
}

// Snapshots lists snapshot files, oldest first.
func (r *Recorder) Snapshots() ([]string, error) { return listSnapshots(r.dir) }

type snap struct {
	path string
	size int64
	mod  time.Time
}

func scan(dir string) ([]snap, error) {
	des, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []snap
	for _, de := range des {
		name := de.Name()
		info, ierr := de.Info()
		if ierr != nil || !info.Mode().IsRegular() {
			continue // only regular files are snapshots or our temp files
		}
		if strings.HasPrefix(name, tmpPrefix) {
			if time.Since(info.ModTime()) > staleTempAge {
				_ = os.Remove(filepath.Join(dir, name))
			}
			continue
		}
		if !strings.HasPrefix(name, "flight-") || !strings.HasSuffix(name, ".trace") {
			continue
		}
		out = append(out, snap{filepath.Join(dir, name), info.Size(), info.ModTime()})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].mod.Equal(out[j].mod) {
			return out[i].mod.Before(out[j].mod)
		}
		return out[i].path < out[j].path
	})
	return out, nil
}

func listSnapshots(dir string) ([]string, error) {
	s, err := scan(dir)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(s))
	for i, x := range s {
		out[i] = x.path
	}
	return out, nil
}

// enforceLocked applies the directory caps, oldest first, never removing
// keep (the snapshot just written). A file that cannot be removed stays; the
// error says so.
func (r *Recorder) enforceLocked(keep string) error {
	snaps, err := scan(r.dir)
	if err != nil {
		return fmt.Errorf("flight: retention: %w", err)
	}
	cutoff := r.cfg.Now().Add(-r.cfg.MaxAge)
	var total int64
	for _, s := range snaps {
		total += s.size
	}
	files := len(snaps)
	var errs []error
	for _, s := range snaps {
		if files <= r.cfg.MaxFiles && total <= r.cfg.MaxTotal && !s.mod.Before(cutoff) {
			break
		}
		if s.path == keep {
			continue
		}
		if rerr := os.Remove(s.path); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
			errs = append(errs, rerr)
			continue
		}
		files--
		total -= s.size
	}
	if len(errs) > 0 {
		return fmt.Errorf("flight: retention: %w", errors.Join(errs...))
	}
	return nil
}

// Snapshotter is what a StallDetector triggers (a *Recorder, or a fake).
type Snapshotter interface {
	Snapshot(reason string) (string, error)
}

// Stall describes one detected stall.
type Stall struct {
	Source   string        // e.g. "go_main", "webview", "ipc"
	Late     time.Duration // how late the beat was when the stall was detected
	Duration time.Duration // total gap once the next beat arrived (0 if it never did)
	// End is the detector's clock reading at the recovery beat, taken once
	// together with Duration: Duration is End minus the previous beat's
	// reading. It carries the monotonic reading of the clock. Zero while the
	// stall is in progress or if no beat arrived. Hosts compare it with
	// other timestamps instead of reading their own clock later, so a delay
	// between the report and the host's read (e.g. a system sleep) cannot
	// skew the comparison.
	End      time.Time
	Snapshot string // snapshot path, "" if none (rate limited, failed or not taken yet)
	Err      error  // snapshot error, if any
}

// StallDetector snapshots when a heartbeat is late.
type StallDetector struct {
	// Source labels stalls (registry enum omniview.stall.source).
	Source string
	// Interval is the expected time between beats.
	Interval time.Duration
	// Threshold is how late a beat may be before it counts as a stall
	// (contract: 250 ms).
	Threshold time.Duration
	// Snap is triggered once per stall, in its own goroutine, so a slow
	// snapshot delays neither the stall reports nor beats. At most one
	// snapshot runs at a time; a stall that starts while one is still
	// running gets none (Err ErrBusy). May be nil (detect only).
	Snap Snapshotter
	// OnStall is called when a stall is detected (Duration 0, no snapshot
	// yet) and again when it ends (Duration, Snapshot and Err set; this call
	// waits for the stall's snapshot to finish). Feed omniview.stall.count
	// from the end call. It must not block.
	OnStall func(Stall)

	clock clock // nil: the real clock
}

// clock and timer abstract time for StallDetector (tests use a fake).
type clock interface {
	Now() time.Time
	NewTimer(d time.Duration) timer
}

type timer interface {
	C() <-chan time.Time
	Reset(d time.Duration) bool
	Stop() bool
}

type realClock struct{}

func (realClock) Now() time.Time                 { return time.Now() }
func (realClock) NewTimer(d time.Duration) timer { return realTimer{time.NewTimer(d)} }

type realTimer struct{ t *time.Timer }

func (t realTimer) C() <-chan time.Time        { return t.t.C }
func (t realTimer) Reset(d time.Duration) bool { return t.t.Reset(d) }
func (t realTimer) Stop() bool                 { return t.t.Stop() }

// Run watches beats until done is closed or beats is closed. Each value on
// beats is one heartbeat. Run blocks; start it in its own goroutine. It
// returns without waiting for a snapshot in progress.
func (d *StallDetector) Run(done <-chan struct{}, beats <-chan time.Time) {
	clk := d.clock
	if clk == nil {
		clk = realClock{}
	}
	w := &stallWatch{d: d, clk: clk, limit: d.Interval + d.Threshold, last: clk.Now(),
		results: make(chan snapResult, 1)}
	w.timer = clk.NewTimer(w.limit)
	defer w.timer.Stop()
	defer w.abandon()
	for {
		select {
		case <-done:
			return
		case _, ok := <-beats:
			if !ok {
				return
			}
			w.beat()
		case <-w.timer.C():
			w.late()
		case res := <-w.results:
			w.snapshotDone(res)
		}
	}
}

// snapResult is the outcome of one stall's snapshot.
type snapResult struct {
	st   *Stall
	path string
	err  error
}

// stallWatch is the state of one StallDetector.Run.
type stallWatch struct {
	d       *StallDetector
	clk     clock
	timer   timer
	limit   time.Duration
	last    time.Time
	cur     *Stall          // the stall in progress, if any
	pending *Stall          // the stall whose snapshot is being written, if any
	ended   bool            // pending has ended; its end report waits for the snapshot
	results chan snapResult // capacity 1: at most one snapshot runs
}

// beat records a heartbeat, ending the current stall if there is one. A beat
// that arrives after the deadline although the timer has not been handled
// yet is a stall too: it is reported (start and end) here.
func (w *stallWatch) beat() {
	now := w.clk.Now()
	gap := now.Sub(w.last)
	if w.cur == nil && gap > w.limit {
		w.start(gap)
	}
	if w.cur != nil {
		w.cur.Duration = gap
		w.cur.End = now
		w.end(w.cur)
		w.cur = nil
	}
	w.last = now
	w.timer.Reset(w.limit)
}

// late handles a missed beat: the first miss starts and reports a stall.
func (w *stallWatch) late() {
	defer w.timer.Reset(w.limit)
	if w.cur != nil {
		return // still stalled; already reported
	}
	w.start(w.clk.Now().Sub(w.last))
}

// start records a stall whose beat is gap after the last one, reports it and
// requests its snapshot.
func (w *stallWatch) start(gap time.Duration) {
	st := &Stall{Source: w.d.Source, Late: gap - w.d.Interval}
	w.cur = st
	if w.d.OnStall != nil {
		w.d.OnStall(*st)
	}
	if w.d.Snap == nil {
		return
	}
	if w.pending != nil {
		st.Err = ErrBusy
		return
	}
	w.pending = st
	snapper, reason, results := w.d.Snap, "stall_"+w.d.Source, w.results
	go func() {
		path, err := snapper.Snapshot(reason)
		results <- snapResult{st: st, path: path, err: err}
	}()
}

// end reports the end of st, or defers the report until its snapshot is done.
func (w *stallWatch) end(st *Stall) {
	if st == w.pending {
		w.ended = true
		return
	}
	if w.d.OnStall != nil {
		w.d.OnStall(*st)
	}
}

// snapshotDone records a finished snapshot and sends a deferred end report.
func (w *stallWatch) snapshotDone(res snapResult) {
	res.st.Snapshot, res.st.Err = res.path, res.err
	w.pending = nil
	if w.ended {
		w.ended = false
		if w.d.OnStall != nil {
			w.d.OnStall(*res.st)
		}
	}
}

// abandon sends the end report that still waits for a snapshot when Run returns.
func (w *stallWatch) abandon() {
	if w.pending == nil || !w.ended {
		return
	}
	st := *w.pending
	st.Err = ErrSnapshotPending
	w.pending, w.ended = nil, false
	if w.d.OnStall != nil {
		w.d.OnStall(st)
	}
}

// Heartbeat calls ping every interval and sends the time after ping returns.
// ping should run something on the monitored loop and wait for it (for
// Wails: application.InvokeSync on the main thread; for the webview: a
// binding round trip). If ping blocks, beats stop and the detector fires; no
// new ping starts until it returns. ping receives done and should give up
// when it is closed. The returned channel closes when done is closed, even
// while a ping is blocked. A non-positive interval returns ErrInterval.
func Heartbeat(done <-chan struct{}, interval time.Duration, ping func(<-chan struct{})) (<-chan time.Time, error) {
	if interval <= 0 {
		return nil, ErrInterval
	}
	out := make(chan time.Time, 1)
	go func() {
		defer close(out)
		t := time.NewTicker(interval)
		defer t.Stop()
		var returned chan struct{} // non-nil while a ping runs
		for {
			select {
			case <-done:
				return
			case <-t.C:
				if returned != nil {
					continue // the previous ping is still blocked
				}
				returned = make(chan struct{})
				go func(c chan struct{}) {
					defer close(c)
					ping(done)
				}(returned)
			case <-returned:
				returned = nil
				select {
				case <-done:
					return // ping returned because done closed: no beat
				default:
				}
				select {
				case out <- time.Now():
				default: // detector is behind; drop the beat
				}
			}
		}
	}()
	return out, nil
}
