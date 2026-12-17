package spool_test

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/spool"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)} }
func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func open(t *testing.T, dir string, o spool.Options, c *clock) *spool.Spool {
	t.Helper()
	o.Now = c.Now
	o.NoSync = true
	s, err := spool.Open(dir, o)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// put stores data and fails the test on error.
func put(t *testing.T, s *spool.Spool, kind string, data []byte) uint64 {
	t.Helper()
	id, err := s.Put(kind, data)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// peek leases the next segment and fails the test on error.
func peek(t *testing.T, s *spool.Spool) *spool.Segment {
	t.Helper()
	seg, err := s.Peek()
	if err != nil {
		t.Fatal(err)
	}
	return seg
}

// nack releases a segment and fails the test on error.
func nack(t *testing.T, s *spool.Spool, id uint64, cause error) {
	t.Helper()
	if err := s.Nack(id, cause); err != nil {
		t.Fatal(err)
	}
}

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func sidecar(dir string, id uint64) string {
	return filepath.Join(dir, fmt.Sprintf("%020d%s", id, spool.RetryExt))
}

func TestPutPeekAckOrder(t *testing.T) {
	c := newClock()
	s := open(t, t.TempDir(), spool.Options{}, c)
	for i := range 3 {
		put(t, s, "traces", fmt.Appendf(nil, "seg-%d", i))
	}
	for i := range 3 {
		seg := peek(t, s)
		if want := fmt.Sprintf("seg-%d", i); string(seg.Data) != want || seg.Meta.Kind != "traces" {
			t.Fatalf("got %q/%s, want %q", seg.Data, seg.Meta.Kind, want)
		}
		if err := s.Ack(seg.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.Ack(seg.ID); !errors.Is(err, spool.ErrNotFound) {
			t.Fatalf("double ack: %v", err)
		}
	}
	if _, err := s.Peek(); !errors.Is(err, spool.ErrEmpty) {
		t.Fatalf("expected ErrEmpty, got %v", err)
	}
	if s.Len() != 0 || s.Bytes() != 0 {
		t.Fatalf("len %d bytes %d", s.Len(), s.Bytes())
	}
	entries, _ := os.ReadDir(s.Dir())
	if len(entries) != 0 {
		t.Fatalf("files left: %v", entries)
	}
}

func TestLeasePreventsDoublePeek(t *testing.T) {
	c := newClock()
	s := open(t, t.TempDir(), spool.Options{}, c)
	put(t, s, "", []byte("a"))
	put(t, s, "", []byte("b"))
	a := peek(t, s)
	b := peek(t, s)
	if a.ID == b.ID {
		t.Fatal("same segment leased twice")
	}
	if _, err := s.Peek(); !errors.Is(err, spool.ErrEmpty) {
		t.Fatal("all leased, expected ErrEmpty")
	}
	if err := s.Ack(999); !errors.Is(err, spool.ErrNotFound) {
		t.Fatal("ack unknown id")
	}
}

func TestNackBackoffAndPoison(t *testing.T) {
	c := newClock()
	s := open(t, t.TempDir(), spool.Options{BaseBackoff: time.Second, MaxBackoff: 4 * time.Second, MaxAttempts: 4}, c)
	id := put(t, s, "crash", []byte("x"))
	wantDelays := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}
	for i, d := range wantDelays {
		seg, err := s.Peek()
		if err != nil || seg.ID != id {
			t.Fatalf("attempt %d: %v", i, err)
		}
		nack(t, s, id, errors.New("503 from gateway"))
		if _, err = s.Peek(); !errors.Is(err, spool.ErrEmpty) {
			t.Fatalf("attempt %d: segment ready before backoff", i)
		}
		next, ok := s.NextReady()
		if !ok || next.Sub(c.Now()) != d {
			t.Fatalf("attempt %d: next ready in %v, want %v", i, next.Sub(c.Now()), d)
		}
		c.Add(d)
	}
	seg := peek(t, s)
	if seg.Meta.Attempts != 3 || seg.Meta.LastError != "503 from gateway" {
		t.Fatalf("meta %+v", seg.Meta)
	}
	nack(t, s, id, nil) // 4th failure: poison
	if s.Len() != 0 || s.Stats().Evicted["poison"] != 1 {
		t.Fatalf("poison not dropped: len %d stats %+v", s.Len(), s.Stats())
	}
	if _, ok := s.NextReady(); ok {
		t.Fatal("NextReady on empty spool")
	}
}

func TestBackoff(t *testing.T) {
	cases := []struct {
		n    int
		want time.Duration
	}{{0, 0}, {1, 30 * time.Second}, {2, time.Minute}, {3, 2 * time.Minute}, {8, time.Hour}, {1000, time.Hour}}
	for _, c := range cases {
		if got := spool.Backoff(c.n, 30*time.Second, time.Hour); got != c.want {
			t.Errorf("Backoff(%d) = %v, want %v", c.n, got, c.want)
		}
	}
}

// evictCounter records OnEvict reports by reason.
type evictCounter struct{ m sync.Map }

func (e *evictCounter) add(r string, n int) {
	v, _ := e.m.LoadOrStore(r, new(atomic.Int64))
	if ctr, ok := v.(*atomic.Int64); ok {
		ctr.Add(int64(n))
	}
}

func (e *evictCounter) get(r string) int64 {
	v, ok := e.m.Load(r)
	if !ok {
		return 0
	}
	ctr, _ := v.(*atomic.Int64)
	return ctr.Load()
}

func TestEvictionCaps(t *testing.T) {
	c := newClock()
	evicted := &evictCounter{}
	t.Run("files", func(t *testing.T) { testEvictFiles(t, c, evicted.add) })
	t.Run("bytes", func(t *testing.T) { testEvictBytes(t, c) })
	t.Run("age", func(t *testing.T) { testEvictAge(t, c, evicted.add) })
	t.Run("leased segment evicted", func(t *testing.T) { testEvictLeased(t, c) })
	for _, r := range []string{"files", "age"} {
		if evicted.get(r) == 0 {
			t.Errorf("OnEvict never reported %s", r)
		}
	}
}

func testEvictFiles(t *testing.T, c *clock, onEvict func(string, int)) {
	s := open(t, t.TempDir(), spool.Options{MaxFiles: 3, OnEvict: onEvict}, c)
	for i := range 5 {
		put(t, s, "", []byte{byte(i)})
	}
	if s.Len() != 3 {
		t.Fatalf("len %d", s.Len())
	}
	if seg := peek(t, s); seg.Data[0] != 2 {
		t.Fatalf("oldest kept should be 2, got %d", seg.Data[0])
	}
}

func testEvictBytes(t *testing.T, c *clock) {
	s := open(t, t.TempDir(), spool.Options{MaxBytes: 100}, c)
	for i := range 5 {
		put(t, s, "", bytes.Repeat([]byte{byte(i)}, 40))
	}
	if s.Bytes() > 100 || s.Len() != 2 {
		t.Fatalf("bytes %d len %d", s.Bytes(), s.Len())
	}
	if _, err := s.Put("", make([]byte, 101)); !errors.Is(err, spool.ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge, got %v", err)
	}
	if s.Stats().Evicted["bytes"] != 3 {
		t.Fatalf("stats %+v", s.Stats())
	}
}

func testEvictAge(t *testing.T, c *clock, onEvict func(string, int)) {
	s := open(t, t.TempDir(), spool.Options{MaxAge: time.Hour, OnEvict: onEvict}, c)
	put(t, s, "", []byte("old"))
	c.Add(30 * time.Minute)
	put(t, s, "", []byte("new"))
	c.Add(31 * time.Minute) // "old" is now 61 min old
	seg, err := s.Peek()
	if err != nil || string(seg.Data) != "new" || s.Len() != 1 {
		t.Fatalf("got %v %v len %d", seg, err, s.Len())
	}
}

func testEvictLeased(t *testing.T, c *clock) {
	s := open(t, t.TempDir(), spool.Options{MaxFiles: 1}, c)
	put(t, s, "", []byte("a"))
	seg := peek(t, s)
	put(t, s, "", []byte("b")) // evicts the leased one
	if err := s.Ack(seg.ID); !errors.Is(err, spool.ErrNotFound) {
		t.Fatalf("ack of evicted segment: %v", err)
	}
}

func TestRestartRecovery(t *testing.T) {
	c := newClock()
	dir := t.TempDir()
	s := open(t, dir, spool.Options{BaseBackoff: time.Minute}, c)
	a := put(t, s, "traces", []byte("first"))
	put(t, s, "metrics", []byte("second"))
	peek(t, s)
	nack(t, s, a, errors.New("offline"))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put("x", []byte("y")); !errors.Is(err, spool.ErrClosed) {
		t.Fatal("put after close")
	}

	// Simulate a crash mid-write: a partial temp file and an orphan sidecar.
	writeFile(t, filepath.Join(dir, spool.TmpPrefix+"12345"), "partial")
	writeFile(t, sidecar(dir, 77), `{"attempts":3}`)
	writeFile(t, filepath.Join(dir, "not-a-segment.seg"), "junk")

	s2 := open(t, dir, spool.Options{BaseBackoff: time.Minute}, c)
	st := s2.Stats()
	if st.Recovered != 2 || st.TempFiles != 1 {
		t.Fatalf("stats %+v", st)
	}
	if _, err := os.Stat(filepath.Join(dir, spool.TmpPrefix+"12345")); !os.IsNotExist(err) {
		t.Fatal("temp file not removed")
	}
	if _, err := os.Stat(sidecar(dir, 77)); !os.IsNotExist(err) {
		t.Fatal("orphan sidecar not removed")
	}
	// "first" is backing off; "second" is ready.
	seg, err := s2.Peek()
	if err != nil || string(seg.Data) != "second" || seg.Meta.Kind != "metrics" {
		t.Fatalf("got %+v %v", seg, err)
	}
	c.Add(time.Minute)
	seg, err = s2.Peek()
	if err != nil || string(seg.Data) != "first" || seg.Meta.Attempts != 1 || seg.Meta.LastError != "offline" {
		t.Fatalf("got %+v %v", seg, err)
	}
	// New ids continue after the recovered ones.
	if id := put(t, s2, "", []byte("third")); id <= a {
		t.Fatalf("id %d not after %d", id, a)
	}
}

func TestCorruptSidecarIsZeroAttempts(t *testing.T) {
	c := newClock()
	dir := t.TempDir()
	s := open(t, dir, spool.Options{}, c)
	id := put(t, s, "traces", []byte("x"))
	writeFile(t, sidecar(dir, id), "{not json")
	s2 := open(t, dir, spool.Options{}, c)
	seg, err := s2.Peek()
	if err != nil || seg.Meta.Attempts != 0 {
		t.Fatalf("%+v %v", seg, err)
	}
}

func TestConcurrentWritersAndUploaders(t *testing.T) {
	c := newClock()
	s := open(t, t.TempDir(), spool.Options{MaxFiles: 10000}, c)
	const writers, per = 8, 100
	var wg sync.WaitGroup
	for w := range writers {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := range per {
				if _, err := s.Put("traces", fmt.Appendf(nil, "%d-%d", w, i)); err != nil {
					t.Error(err)
				}
			}
		}(w)
	}
	seen := &sync.Map{}
	var acked atomic.Int64
	done := make(chan struct{})
	var uw sync.WaitGroup
	for range 4 {
		uw.Add(1)
		go func() {
			defer uw.Done()
			upload(t, s, done, seen, &acked)
		}()
	}
	wg.Wait()
	close(done)
	uw.Wait()
	if acked.Load() != writers*per {
		t.Fatalf("acked %d, want %d", acked.Load(), writers*per)
	}
}

// upload drains s until done is closed and the spool is empty, checking that
// no segment is delivered twice.
func upload(t *testing.T, s *spool.Spool, done <-chan struct{}, seen *sync.Map, acked *atomic.Int64) {
	for {
		seg, err := s.Peek()
		if errors.Is(err, spool.ErrEmpty) {
			select {
			case <-done:
				if s.Len() == 0 {
					return
				}
			default:
			}
			time.Sleep(time.Millisecond)
			continue
		}
		if err != nil {
			t.Error(err)
			return
		}
		if _, dup := seen.LoadOrStore(string(seg.Data), true); dup {
			t.Errorf("segment %q delivered twice", seg.Data)
		}
		if err = s.Ack(seg.ID); err != nil {
			t.Error(err)
		}
		acked.Add(1)
	}
}

func BenchmarkPutPeekAck(b *testing.B) {
	for _, fsync := range []bool{false, true} {
		b.Run(fmt.Sprintf("fsync=%v", fsync), func(b *testing.B) {
			s, err := spool.Open(b.TempDir(), spool.Options{NoSync: !fsync})
			if err != nil {
				b.Fatal(err)
			}
			data := bytes.Repeat([]byte("x"), 16<<10)
			b.SetBytes(int64(len(data)))
			b.ResetTimer()
			for range b.N {
				if _, err = s.Put("traces", data); err != nil {
					b.Fatal(err)
				}
				seg, perr := s.Peek()
				if perr != nil {
					b.Fatal(perr)
				}
				if err = s.Ack(seg.ID); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func segPath(dir string, id uint64) string { return filepath.Join(dir, fmt.Sprintf("%020d.seg", id)) }

// blockFile replaces path with a non-empty directory: reads of it fail with an
// error other than "not found", and deleting it fails.
func blockFile(t *testing.T, path string) func() {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Join(path, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if rerr := os.RemoveAll(path); rerr != nil {
			t.Fatal(rerr)
		}
		writeFile(t, path, string(data))
	}
}

func TestPeekKeepsSegmentOnReadError(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, spool.Options{}, newClock())
	id := put(t, s, "traces", []byte("data"))
	restore := blockFile(t, segPath(dir, id))
	if _, err := s.Peek(); err == nil || errors.Is(err, spool.ErrEmpty) {
		t.Fatalf("Peek on an unreadable segment: %v", err)
	}
	if s.Len() != 1 {
		t.Fatalf("segment dropped after a read error: len %d", s.Len())
	}
	restore()
	if seg := peek(t, s); seg.ID != id || string(seg.Data) != "data" {
		t.Fatalf("got %+v", seg)
	}
}

func TestAckReportsDeleteFailure(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, spool.Options{}, newClock())
	put(t, s, "traces", []byte("data"))
	seg := peek(t, s)
	restore := blockFile(t, segPath(dir, seg.ID))
	if err := s.Ack(seg.ID); err == nil {
		t.Fatal("Ack succeeded although the segment could not be deleted")
	}
	if s.Len() != 1 || s.Stats().RemoveErrors != 1 {
		t.Fatalf("len %d, stats %+v", s.Len(), s.Stats())
	}
	restore()
	if err := s.Ack(seg.ID); err != nil {
		t.Fatalf("retried Ack: %v", err)
	}
	if s.Len() != 0 {
		t.Fatalf("len %d after Ack", s.Len())
	}
}

func TestAgeCapChecksEverySegment(t *testing.T) {
	c := newClock() // 12:00
	s := open(t, t.TempDir(), spool.Options{MaxAge: time.Hour}, c)
	newer := put(t, s, "traces", []byte("created 12:00"))
	c.Add(-2 * time.Hour) // the clock is set back to 10:00
	put(t, s, "traces", []byte("created 10:00"))
	c.Add(90 * time.Minute) // 11:30: only the 10:00 segment is older than an hour
	seg := peek(t, s)
	if seg.ID != newer || s.Len() != 1 {
		t.Fatalf("got segment %d, len %d", seg.ID, s.Len())
	}
}

func TestCallsAfterCloseFail(t *testing.T) {
	s := open(t, t.TempDir(), spool.Options{}, newClock())
	put(t, s, "traces", []byte("x"))
	seg := peek(t, s)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Ack(seg.ID); !errors.Is(err, spool.ErrClosed) {
		t.Errorf("Ack after Close: %v", err)
	}
	if err := s.Nack(seg.ID, nil); !errors.Is(err, spool.ErrClosed) {
		t.Errorf("Nack after Close: %v", err)
	}
	if _, err := s.Put("traces", []byte("y")); !errors.Is(err, spool.ErrClosed) {
		t.Errorf("Put after Close: %v", err)
	}
}
