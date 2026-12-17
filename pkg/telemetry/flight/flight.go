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
	dir  string
	cfg  Config
	fr   *trace.FlightRecorder
	mu   sync.Mutex
	last time.Time
	busy bool
}

// Start starts the flight recorder and prepares dir.
func Start(dir string, cfg Config) (*Recorder, error) {
	cfg.defaults()
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return nil, err
	}
	fr := trace.NewFlightRecorder(trace.FlightRecorderConfig{MinAge: cfg.MinAge, MaxBytes: cfg.MaxBytes})
	if err := fr.Start(); err != nil {
		return nil, err
	}
	r := &Recorder{dir: dir, cfg: cfg, fr: fr}
	r.mu.Lock()
	r.enforceLocked()
	r.mu.Unlock()
	return r, nil
}

// Stop stops recording. Snapshots already written stay.
func (r *Recorder) Stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fr.Enabled() {
		r.fr.Stop()
	}
}

// Enabled reports whether the recorder is running.
func (r *Recorder) Enabled() bool { return r.fr.Enabled() }

var reasonRe = regexp.MustCompile(`[^a-z0-9_-]+`)

// Snapshot writes the current window to <dir>/flight-<utc time>-<reason>.trace
// (atomically) and returns the path. At most one snapshot per MinInterval;
// calls inside the interval return ErrRateLimited. The reason is reduced to
// [a-z0-9_-] and 32 characters.
func (r *Recorder) Snapshot(reason string) (string, error) {
	r.mu.Lock()
	if !r.fr.Enabled() {
		r.mu.Unlock()
		return "", ErrNotRunning
	}
	if r.busy {
		r.mu.Unlock()
		return "", ErrBusy
	}
	now := r.cfg.Now()
	if !r.last.IsZero() && now.Sub(r.last) < r.cfg.MinInterval {
		r.mu.Unlock()
		return "", ErrRateLimited
	}
	r.last, r.busy = now, true
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.busy = false
		r.mu.Unlock()
	}()

	name := fmt.Sprintf("flight-%s-%s.trace", now.UTC().Format("20060102T150405.000Z"), sanitizeReason(reason))
	path := filepath.Join(r.dir, name)
	if err := r.writeTo(path); err != nil {
		return "", err
	}
	_ = os.Chtimes(path, now, now)
	r.mu.Lock()
	r.enforceLocked()
	r.mu.Unlock()
	return path, nil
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

// writeTo writes the recorder's window to a temp file and renames it to path.
func (r *Recorder) writeTo(path string) error {
	f, err := os.CreateTemp(r.dir, tmpPrefix+"*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err = r.fr.WriteTo(f); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err = f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err = os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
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
		if ierr != nil {
			continue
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

// enforceLocked applies the directory caps, oldest first.
func (r *Recorder) enforceLocked() {
	snaps, err := scan(r.dir)
	if err != nil {
		return
	}
	cutoff := r.cfg.Now().Add(-r.cfg.MaxAge)
	var total int64
	for _, s := range snaps {
		total += s.size
	}
	for len(snaps) > 0 && (len(snaps) > r.cfg.MaxFiles || total > r.cfg.MaxTotal || snaps[0].mod.Before(cutoff)) {
		_ = os.Remove(snaps[0].path)
		total -= snaps[0].size
		snaps = snaps[1:]
	}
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
	Snapshot string        // snapshot path, "" if none (rate limited or failed)
	Err      error         // snapshot error, if any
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
	// Snap is triggered once per stall. May be nil (detect only).
	Snap Snapshotter
	// OnStall is called when a stall is detected (Duration 0) and again
	// when it ends (Duration set). Feed omniview.stall.count from the end
	// call. It must not block.
	OnStall func(Stall)
}

// Run watches beats until done is closed or beats is closed. Each value on
// beats is one heartbeat. Run blocks; start it in its own goroutine.
func (d *StallDetector) Run(done <-chan struct{}, beats <-chan time.Time) {
	w := &stallWatch{d: d, limit: d.Interval + d.Threshold, last: time.Now()}
	w.timer = time.NewTimer(w.limit)
	defer w.timer.Stop()
	for {
		select {
		case <-done:
			return
		case _, ok := <-beats:
			if !ok {
				return
			}
			w.beat()
		case <-w.timer.C:
			w.late()
		}
	}
}

// stallWatch is the state of one StallDetector.Run.
type stallWatch struct {
	d     *StallDetector
	timer *time.Timer
	limit time.Duration
	last  time.Time
	cur   *Stall // the stall in progress, if any
}

// beat records a heartbeat, ending the current stall if there is one.
func (w *stallWatch) beat() {
	now := time.Now()
	if w.cur != nil {
		w.cur.Duration = now.Sub(w.last)
		if w.d.OnStall != nil {
			w.d.OnStall(*w.cur)
		}
		w.cur = nil
	}
	w.last = now
	if !w.timer.Stop() {
		select {
		case <-w.timer.C:
		default:
		}
	}
	w.timer.Reset(w.limit)
}

// late handles a missed beat: the first miss starts and reports a stall.
func (w *stallWatch) late() {
	defer w.timer.Reset(w.limit)
	if w.cur != nil {
		return // still stalled; already reported
	}
	st := Stall{Source: w.d.Source, Late: time.Since(w.last) - w.d.Interval}
	if w.d.Snap != nil {
		st.Snapshot, st.Err = w.d.Snap.Snapshot("stall_" + w.d.Source)
	}
	w.cur = &st
	if w.d.OnStall != nil {
		w.d.OnStall(st)
	}
}

// Heartbeat calls ping every interval and sends the time after ping returns.
// ping should run something on the monitored loop and wait for it (for
// Wails: application.InvokeSync on the main thread; for the webview: a
// binding round trip). If ping blocks, beats stop and the detector fires.
// The returned channel closes when done is closed.
func Heartbeat(done <-chan struct{}, interval time.Duration, ping func()) <-chan time.Time {
	out := make(chan time.Time, 1)
	go func() {
		defer close(out)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				ping()
				select {
				case out <- time.Now():
				case <-done:
					return
				default: // detector is behind; drop the beat
				}
			}
		}
	}()
	return out
}
