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

func TestStallDetector(t *testing.T) {
	beats := make(chan time.Time)
	done := make(chan struct{})
	snap := &countingSnap{}
	var mu sync.Mutex
	var events []flight.Stall
	d := &flight.StallDetector{
		Source: "go_main", Interval: 20 * time.Millisecond, Threshold: 100 * time.Millisecond, Snap: snap,
		OnStall: func(s flight.Stall) { mu.Lock(); events = append(events, s); mu.Unlock() },
	}
	finished := make(chan struct{})
	go func() { d.Run(done, beats); close(finished) }()

	beat := func(n int) {
		for i := 0; i < n; i++ {
			beats <- time.Now()
			time.Sleep(20 * time.Millisecond)
		}
	}
	beat(5)
	time.Sleep(500 * time.Millisecond) // the stall
	beat(5)
	close(done)
	<-finished

	mu.Lock()
	defer mu.Unlock()
	if len(events) != 2 {
		t.Fatalf("events %+v", events)
	}
	if events[0].Duration != 0 || events[0].Snapshot != "/tmp/fake-stall_go_main" ||
		events[0].Late < 100*time.Millisecond {
		t.Errorf("start event %+v", events[0])
	}
	if events[1].Duration < 450*time.Millisecond {
		t.Errorf("end event %+v", events[1])
	}
	if snap.n.Load() != 1 {
		t.Errorf("snapshots %d, want 1 per stall", snap.n.Load())
	}
}

func TestHeartbeatDetectsBlockedLoop(t *testing.T) {
	done := make(chan struct{})
	defer close(done)
	var blocked atomic.Bool
	release := make(chan struct{})
	ping := func() {
		if blocked.Load() {
			<-release
		}
	}
	stalls := make(chan flight.Stall, 4)
	d := &flight.StallDetector{Source: "webview", Interval: 10 * time.Millisecond, Threshold: 80 * time.Millisecond,
		OnStall: func(s flight.Stall) { stalls <- s }}
	go d.Run(done, flight.Heartbeat(done, 10*time.Millisecond, ping))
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
	case <-time.After(2 * time.Second):
		t.Fatal("stall not detected")
	}
	blocked.Store(false)
	close(release)
	select {
	case s := <-stalls:
		if s.Duration == 0 {
			t.Errorf("end event %+v", s)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stall end not reported")
	}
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
