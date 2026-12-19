package flight_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/flight"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func busyWork(d time.Duration) {
	end := time.Now().Add(d)
	var wg sync.WaitGroup
	for time.Now().Before(end) {
		wg.Add(1)
		go func() { defer wg.Done(); _ = sha256.Sum256(make([]byte, 4096)) }()
		wg.Wait()
	}
}

func TestSnapshotRateLimitAndCaps(t *testing.T) {
	dir := t.TempDir()
	clk := &fakeClock{t: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)}
	r, err := flight.Start(dir, flight.Config{MinAge: time.Second, MaxBytes: 1 << 20, MaxFiles: 3, Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Stop()
	if !r.Enabled() {
		t.Fatal("not enabled")
	}
	busyWork(50 * time.Millisecond)

	p, err := r.Snapshot("Report Slowness!/../x")
	if err != nil {
		t.Fatal(err)
	}
	checkTraceFile(t, dir, p)

	if _, err = r.Snapshot("again"); !errors.Is(err, flight.ErrRateLimited) {
		t.Fatalf("expected ErrRateLimited, got %v", err)
	}
	for range 4 {
		clk.Add(61 * time.Second)
		busyWork(5 * time.Millisecond)
		if _, err = r.Snapshot(""); err != nil {
			t.Fatal(err)
		}
	}
	snaps, _ := r.Snapshots()
	if len(snaps) != 3 {
		t.Fatalf("caps: %d snapshots kept", len(snaps))
	}
	if !strings.Contains(snaps[2], "manual") {
		t.Errorf("empty reason should become manual: %v", snaps)
	}
	if _, err = os.Stat(p); !os.IsNotExist(err) {
		t.Error("oldest snapshot not evicted")
	}

	// Age cap applies on the next snapshot.
	clk.Add(8 * 24 * time.Hour)
	if _, err = r.Snapshot("late"); err != nil {
		t.Fatal(err)
	}
	if snaps, _ = r.Snapshots(); len(snaps) != 1 {
		t.Errorf("age cap: %d snapshots", len(snaps))
	}

	r.Stop()
	clk.Add(time.Hour)
	if _, err = r.Snapshot("x"); !errors.Is(err, flight.ErrNotRunning) {
		t.Errorf("after stop: %v", err)
	}
	checkNoTempFiles(t, dir)
}

// checkTraceFile checks that p is a sanitised snapshot name in dir holding a Go execution trace.
func checkTraceFile(t *testing.T, dir, p string) {
	t.Helper()
	if filepath.Dir(p) != dir || !strings.Contains(filepath.Base(p), "report_slowness_") ||
		strings.Contains(filepath.Base(p), "/") {
		t.Errorf("path %s", p)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) < 64 || !bytes.HasPrefix(b, []byte("go 1.")) || !bytes.Contains(b[:16], []byte("trace")) {
		t.Errorf("not a Go execution trace: %q", b[:min(len(b), 16)])
	}
	t.Logf("snapshot %d bytes", len(b))
}

func checkNoTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Errorf("temp file left: %s", e.Name())
		}
	}
}

type countingSnap struct{ n atomic.Int32 }

func (c *countingSnap) Snapshot(reason string) (string, error) {
	c.n.Add(1)
	return "/tmp/fake-" + reason, nil
}

// manualClock is a fake clock for StallDetector: time moves only on Advance,
// which fires the timers whose deadline has passed (unless fire is false).
type manualClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*manualTimer
}

type manualTimer struct {
	clk      *manualClock
	c        chan time.Time
	deadline time.Time
	active   bool
}

func newManualClock() *manualClock {
	return &manualClock{now: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)}
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *manualClock) NewTimer(d time.Duration) flight.Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &manualTimer{clk: c, c: make(chan time.Time, 1), deadline: c.now.Add(d), active: true}
	c.timers = append(c.timers, t)
	return t
}

// Advance moves the clock forward and, if fire is set, fires due timers.
func (c *manualClock) Advance(d time.Duration, fire bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	if !fire {
		return
	}
	for _, t := range c.timers {
		if t.active && !t.deadline.After(c.now) {
			t.active = false
			select {
			case t.c <- c.now:
			default:
			}
		}
	}
}

func (t *manualTimer) C() <-chan time.Time { return t.c }

func (t *manualTimer) Reset(d time.Duration) bool {
	t.clk.mu.Lock()
	defer t.clk.mu.Unlock()
	was := t.active
	t.deadline, t.active = t.clk.now.Add(d), true
	select { // like a Go 1.23+ timer: no stale tick after Reset
	case <-t.c:
	default:
	}
	return was
}

func (t *manualTimer) Stop() bool {
	t.clk.mu.Lock()
	defer t.clk.mu.Unlock()
	was := t.active
	t.active = false
	return was
}

// stallHarness runs a StallDetector on a manual clock and collects its reports.
type stallHarness struct {
	clk      *manualClock
	beats    chan time.Time
	done     chan struct{}
	finished chan struct{}
	events   chan flight.Stall
	reads    atomic.Int32 // clock readings taken by the detector
	expected int32        // clock readings and timer resets the detector makes once it has handled all that was sent
}

// detectorClock counts the readings the detector takes and the resets of its timer.
type detectorClock struct {
	*manualClock
	reads *atomic.Int32
}

func (c detectorClock) Now() time.Time {
	c.reads.Add(1)
	return c.manualClock.Now()
}

func (c detectorClock) NewTimer(d time.Duration) flight.Timer {
	return countedTimer{c.manualClock.NewTimer(d), c.reads}
}

// countedTimer counts the resets of the detector's timer, which it makes last when it handles
// a beat or a missed beat: the timer is armed for the next deadline only after that.
type countedTimer struct {
	flight.Timer
	reads *atomic.Int32
}

func (t countedTimer) Reset(d time.Duration) bool {
	was := t.Timer.Reset(d)
	t.reads.Add(1)
	return was
}

// settle blocks until the detector has read the clock for everything sent and
// reported so far, so that it is idle and the clock may move. The detector reads
// the clock once when it starts. It reads it and then resets its timer once for
// each beat and once for each missed beat its timer reports.
func (h *stallHarness) settle(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for h.reads.Load() < h.expected {
		if time.Now().After(deadline) {
			t.Fatalf("detector read the clock %d times, want %d", h.reads.Load(), h.expected)
		}
		runtime.Gosched()
	}
}

// advance moves the clock once the detector is idle.
func (h *stallHarness) advance(t *testing.T, d time.Duration, fire bool) {
	t.Helper()
	h.settle(t)
	h.clk.Advance(d, fire)
}

// send gives the detector a beat.
func (h *stallHarness) send(v time.Time) {
	h.expected += 2 // a reading and a timer reset
	h.beats <- v
}

// timerFired notes that a stall report came from the detector's timer, which read the clock and reset the timer.
func (h *stallHarness) timerFired() { h.expected += 2 }

func startStallDetector(t *testing.T, snap flight.Snapshotter) *stallHarness {
	t.Helper()
	h := &stallHarness{
		clk: newManualClock(), beats: make(chan time.Time), done: make(chan struct{}),
		finished: make(chan struct{}), events: make(chan flight.Stall, 16),
	}
	d := &flight.StallDetector{
		Source: "go_main", Interval: 20 * time.Millisecond, Threshold: 100 * time.Millisecond, Snap: snap,
		OnStall: func(s flight.Stall) { h.events <- s },
	}
	flight.SetClock(d, detectorClock{h.clk, &h.reads})
	go func() { d.Run(h.done, h.beats); close(h.finished) }()
	t.Cleanup(h.stop)
	h.expected = 1 // Run reads the clock when it starts
	h.send(h.clk.Now())
	return h
}

// healthy sends n on-time beats. Each is handled before the clock moves again.
func (h *stallHarness) healthy(t *testing.T, n int) {
	t.Helper()
	for range n {
		h.advance(t, 20*time.Millisecond, true)
		h.send(h.clk.Now())
	}
}

func (h *stallHarness) stop() {
	select {
	case <-h.done:
	default:
		close(h.done)
	}
	<-h.finished
}

func (h *stallHarness) next(t *testing.T) flight.Stall {
	t.Helper()
	select {
	case s := <-h.events:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("no stall report")
		return flight.Stall{}
	}
}

func (h *stallHarness) none(t *testing.T) {
	t.Helper()
	select {
	case s := <-h.events:
		t.Fatalf("unexpected stall report %+v", s)
	default:
	}
}

func TestStallDetector(t *testing.T) {
	snap := &countingSnap{}
	h := startStallDetector(t, snap)
	h.healthy(t, 5)
	h.none(t)

	lastBeat := h.clk.Now()
	h.advance(t, 500*time.Millisecond, true) // the stall: the timer fires
	start := h.next(t)
	h.timerFired()
	if start.Duration != 0 || start.Snapshot != "" || start.Late < 100*time.Millisecond || start.Source != "go_main" {
		t.Errorf("start event %+v", start)
	}
	h.advance(t, 20*time.Millisecond, true)
	recovery := h.clk.Now()
	h.send(recovery) // the first beat ends the stall
	end := h.next(t)
	if end.Duration < 500*time.Millisecond || end.Snapshot != "/tmp/fake-stall_go_main" || end.Err != nil {
		t.Errorf("end event %+v", end)
	}
	if !end.End.Equal(recovery) || end.End.Sub(lastBeat) != end.Duration {
		t.Errorf("End %v, want %v; Duration %v, want End-%v", end.End, recovery, end.Duration, lastBeat)
	}
	if !start.End.IsZero() {
		t.Errorf("start event End %v, want zero", start.End)
	}
	h.stop()
	h.none(t)
	if snap.n.Load() != 1 {
		t.Errorf("snapshots %d, want 1 per stall", snap.n.Load())
	}
}

func TestStallDetectorLateBeatBeforeTimer(t *testing.T) {
	snap := &countingSnap{}
	h := startStallDetector(t, snap)
	h.healthy(t, 2)
	// The beat arrives after the deadline, before the timer is handled.
	h.advance(t, 400*time.Millisecond, false)
	h.send(h.clk.Now())
	start, end := h.next(t), h.next(t)
	if start.Duration != 0 || start.Late < 300*time.Millisecond {
		t.Errorf("start event %+v", start)
	}
	if end.Duration < 400*time.Millisecond || end.Snapshot == "" {
		t.Errorf("end event %+v", end)
	}
	if snap.n.Load() != 1 {
		t.Errorf("snapshots %d", snap.n.Load())
	}
}

// blockingSnap blocks every Snapshot until release is closed.
type blockingSnap struct {
	started chan struct{}
	release chan struct{}
}

func (b *blockingSnap) Snapshot(string) (string, error) {
	b.started <- struct{}{}
	<-b.release
	return "/tmp/slow.trace", nil
}

func TestStallDetectorSlowSnapshot(t *testing.T) {
	snap := &blockingSnap{started: make(chan struct{}, 1), release: make(chan struct{})}
	h := startStallDetector(t, snap)
	h.healthy(t, 2)
	h.advance(t, 300*time.Millisecond, true)
	if s := h.next(t); s.Duration != 0 {
		t.Fatalf("start event %+v", s)
	}
	h.timerFired()
	<-snap.started
	// Beats are handled while the snapshot is written; the end report waits for it.
	h.healthy(t, 3)
	h.none(t)
	close(snap.release)
	end := h.next(t)
	if end.Snapshot != "/tmp/slow.trace" || end.Duration < 300*time.Millisecond ||
		end.Duration > 400*time.Millisecond {
		t.Errorf("end event %+v (duration must stop at the first beat)", end)
	}
}

func TestStallDetectorStopsDuringSnapshot(t *testing.T) {
	snap := &blockingSnap{started: make(chan struct{}, 1), release: make(chan struct{})}
	defer close(snap.release)
	h := startStallDetector(t, snap)
	h.advance(t, 300*time.Millisecond, true)
	h.next(t)
	h.timerFired()
	<-snap.started
	h.send(h.clk.Now()) // ends the stall; the report waits for the snapshot
	h.stop()            // must not wait for the snapshot
	if end := h.next(t); !errors.Is(end.Err, flight.ErrSnapshotPending) {
		t.Errorf("end event %+v", end)
	}
}

func TestHeartbeatRejectsBadInterval(t *testing.T) {
	if _, err := flight.Heartbeat(make(chan struct{}), 0, func(<-chan struct{}) {}); !errors.Is(err, flight.ErrInterval) {
		t.Errorf("interval 0: %v", err)
	}
}

func TestHeartbeatDetectsBlockedLoop(t *testing.T) {
	done := make(chan struct{})
	var stopOnce sync.Once
	stop := func() { stopOnce.Do(func() { close(done) }) }
	defer stop()
	var blocked atomic.Bool
	release := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	ping := func(cancel <-chan struct{}) {
		if blocked.Load() {
			select {
			case <-release:
			case <-cancel:
			}
		}
	}
	stalls := make(chan flight.Stall, 4)
	// Generous threshold: a healthy loop under the race detector on a busy CI
	// machine must not look stalled.
	d := &flight.StallDetector{Source: "webview", Interval: 10 * time.Millisecond, Threshold: time.Second,
		OnStall: func(s flight.Stall) { stalls <- s }}
	beats, err := flight.Heartbeat(done, 10*time.Millisecond, ping)
	if err != nil {
		t.Fatal(err)
	}
	go d.Run(done, beats)
	time.Sleep(100 * time.Millisecond)
	select {
	case s := <-stalls:
		t.Fatalf("false stall %+v", s)
	default:
	}
	blocked.Store(true)
	select {
	case s := <-stalls:
		if s.Source != "webview" || s.Snapshot != "" {
			t.Errorf("stall %+v", s)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("stall not detected")
	}
	blocked.Store(false)
	releaseOnce.Do(func() { close(release) })
	select {
	case s := <-stalls:
		if s.Duration == 0 {
			t.Errorf("end event %+v", s)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("stall end not reported")
	}
}

func TestHeartbeatClosesWhileBlocked(t *testing.T) {
	done := make(chan struct{})
	pinged := make(chan struct{}, 1)
	beats, err := flight.Heartbeat(done, time.Millisecond, func(cancel <-chan struct{}) {
		select {
		case pinged <- struct{}{}:
		default:
		}
		<-cancel
	})
	if err != nil {
		t.Fatal(err)
	}
	<-pinged
	close(done)
	select {
	case _, ok := <-beats:
		if ok {
			t.Fatal("beat from a blocked ping")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("heartbeat channel not closed while a ping was blocked")
	}
}

func TestSnapshotNamesAndCaps(t *testing.T) {
	dir := t.TempDir()
	clk := &fakeClock{t: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)}
	r, err := flight.Start(dir, flight.Config{MinAge: time.Second, MaxBytes: 1 << 20, MinInterval: time.Nanosecond,
		Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Stop()
	busyWork(20 * time.Millisecond)
	// Two snapshots at the same clock reading and reason keep distinct files.
	p1, err := r.Snapshot("same")
	if err != nil {
		t.Fatal(err)
	}
	clk.Add(time.Microsecond)
	p2, err := r.Snapshot("same")
	if err != nil {
		t.Fatal(err)
	}
	if p1 == p2 {
		t.Fatalf("second snapshot replaced the first: %s", p1)
	}
	// A directory that looks like a snapshot is neither listed nor removed.
	fake := filepath.Join(dir, "flight-00000000T000000.000Z-old.trace")
	if err = os.Mkdir(fake, 0o700); err != nil {
		t.Fatal(err)
	}
	if snaps, _ := r.Snapshots(); len(snaps) != 2 {
		t.Errorf("snapshots %v", snaps)
	}
	if _, err = os.Stat(fake); err != nil {
		t.Errorf("directory removed: %v", err)
	}
}

func TestSnapshotLargerThanCap(t *testing.T) {
	dir := t.TempDir()
	r, err := flight.Start(dir, flight.Config{MinAge: time.Second, MaxBytes: 1 << 20, MinInterval: time.Nanosecond,
		MaxTotal: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Stop()
	busyWork(20 * time.Millisecond)
	if p, serr := r.Snapshot("big"); !errors.Is(serr, flight.ErrTooLarge) || p != "" {
		t.Fatalf("got %q, %v", p, serr)
	}
	if snaps, _ := r.Snapshots(); len(snaps) != 0 {
		t.Errorf("oversized snapshot kept: %v", snaps)
	}
	checkNoTempFiles(t, dir)
}

// Benchmarks: the same workloads with the recorder off and on. Compare with
//
//	go test ./pkg/telemetry/flight -run XXX -bench . -benchtime 2s -count 5
func cpuWork() {
	buf := make([]byte, 64<<10)
	sum := sha256.Sum256(buf)
	runtime.KeepAlive(sum)
}

// goroutineWork exercises the scheduler (the events the tracer records most).
func goroutineWork() {
	ch := make(chan int)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for v := range ch {
			_ = v
		}
	}()
	for i := 0; i < 64; i++ {
		ch <- i
	}
	close(ch)
	wg.Wait()
}

func benchWith(b *testing.B, on bool, work func()) {
	if on {
		r, err := flight.Start(b.TempDir(), flight.Config{})
		if err != nil {
			b.Fatal(err)
		}
		defer r.Stop()
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		work()
	}
	b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "ops/s")
}

func BenchmarkCPUBound(b *testing.B) {
	b.Run("recorder=off", func(b *testing.B) { benchWith(b, false, cpuWork) })
	b.Run("recorder=on", func(b *testing.B) { benchWith(b, true, cpuWork) })
}

func BenchmarkGoroutineHeavy(b *testing.B) {
	b.Run("recorder=off", func(b *testing.B) { benchWith(b, false, goroutineWork) })
	b.Run("recorder=on", func(b *testing.B) { benchWith(b, true, goroutineWork) })
}

// mixedWork approximates an Omniview event: decode a ~6 KiB JSON object (a
// Kubernetes resource), hand it to a worker goroutine, wait for the result.
func newMixedWork() func() {
	m := map[string]any{}
	for i := range 120 {
		m[fmt.Sprintf("field_%03d", i)] = map[string]any{"name": "pod-abcdef-12345", "ready": true, "restarts": i}
	}
	doc, _ := json.Marshal(m)
	return func() {
		res := make(chan int, 1)
		go func() {
			var v map[string]any
			_ = json.Unmarshal(doc, &v)
			res <- len(v)
		}()
		<-res
	}
}

func BenchmarkMixedEvent(b *testing.B) {
	mixedWork := newMixedWork()
	b.Run("recorder=off", func(b *testing.B) { benchWith(b, false, mixedWork) })
	b.Run("recorder=on", func(b *testing.B) { benchWith(b, true, mixedWork) })
}

func BenchmarkSnapshot(b *testing.B) {
	r, err := flight.Start(b.TempDir(), flight.Config{MinInterval: time.Nanosecond, MaxFiles: 2})
	if err != nil {
		b.Fatal(err)
	}
	defer r.Stop()
	busyWork(200 * time.Millisecond)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err = r.Snapshot("bench"); err != nil && !errors.Is(err, flight.ErrRateLimited) {
			b.Fatal(err)
		}
	}
}

func TestStopDuringSnapshot(t *testing.T) {
	r, err := flight.Start(t.TempDir(), flight.Config{MinAge: time.Second, MaxBytes: 1 << 20,
		MinInterval: time.Nanosecond})
	if err != nil {
		t.Fatal(err)
	}
	busyWork(20 * time.Millisecond)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 20 {
			_, _ = r.Snapshot("x")
			_ = r.Enabled()
		}
	}()
	r.Stop() // must not race with the runtime calls above (go test -race)
	wg.Wait()
	if r.Enabled() {
		t.Error("enabled after Stop")
	}
}
