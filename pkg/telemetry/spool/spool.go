// Package spool is the hub's bounded on-disk upload queue (contract section 8,
// telemetry/spool/). Producers Put opaque segments (gzip OTLP protobuf, crash
// reports, bundles); one or more uploaders Peek the oldest ready segment, try
// to send it, and Ack (delete) or Nack (retry later with exponential backoff).
//
// Guarantees:
//
//   - Atomic writes: data goes to a temp file, is fsynced and renamed into
//     place, so a crash never exposes a half-written segment. Leftover temp
//     files are deleted on Open.
//   - Bounded: byte, count and age caps; when a cap is exceeded the oldest
//     segments are evicted first (telemetry is best effort; new data wins).
//     Segments that fail MaxAttempts times are dropped as poison.
//   - Crash-safe retry state: attempts and the next attempt time live in a
//     small sidecar written the same atomic way; a missing or corrupt sidecar
//     means "zero attempts".
//   - Concurrency: safe for concurrent Put/Peek/Ack/Nack from many goroutines.
//     A peeked segment is leased so two uploaders never get the same one.
//     One process should own a spool directory (the hub); this package does
//     not lock the directory against other processes.
//
// File layout: <seq>.seg (data) and <seq>.retry (JSON) where seq is a
// zero-padded, monotonically increasing number; the creation time is stored
// in the file's modification time and in the sidecar.
package spool

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Errors.
var (
	ErrEmpty    = errors.New("spool: no segment ready")
	ErrTooLarge = errors.New("spool: segment larger than MaxBytes")
	ErrNotFound = errors.New("spool: segment not found (acked, evicted or never leased)")
	ErrClosed   = errors.New("spool: closed")
)

// Options configures a spool. Zero values take the contract defaults.
type Options struct {
	MaxBytes    int64         // default 50 MiB
	MaxFiles    int           // default 2000
	MaxAge      time.Duration // default 7 days
	MaxAttempts int           // default 10; 0 uses the default, <0 disables
	BaseBackoff time.Duration // default 30 s
	MaxBackoff  time.Duration // default 1 h
	// Now is the clock (tests). Default time.Now.
	Now func() time.Time
	// OnEvict is called with the reason ("bytes", "files", "age" or
	// "poison") and the number of segments dropped. It runs with the spool
	// lock held: keep it cheap and never call back into the spool.
	OnEvict func(reason string, n int)
	// NoSync skips fsync (tests and benchmarks only).
	NoSync bool
}

// Contract defaults for Options.
const (
	DefaultMaxBytes    = 50 << 20
	DefaultMaxFiles    = 2000
	DefaultMaxAge      = 7 * 24 * time.Hour
	DefaultMaxAttempts = 10
	DefaultBaseBackoff = 30 * time.Second
	DefaultMaxBackoff  = time.Hour

	// maxLastErrorLen caps Meta.LastError.
	maxLastErrorLen = 200
	dirMode         = 0o700
)

func (o *Options) defaults() {
	if o.MaxBytes <= 0 {
		o.MaxBytes = DefaultMaxBytes
	}
	if o.MaxFiles <= 0 {
		o.MaxFiles = DefaultMaxFiles
	}
	if o.MaxAge <= 0 {
		o.MaxAge = DefaultMaxAge
	}
	if o.MaxAttempts == 0 {
		o.MaxAttempts = DefaultMaxAttempts
	}
	if o.BaseBackoff <= 0 {
		o.BaseBackoff = DefaultBaseBackoff
	}
	if o.MaxBackoff <= 0 {
		o.MaxBackoff = DefaultMaxBackoff
	}
	if o.Now == nil {
		o.Now = time.Now
	}
}

// Meta is the retry state of a segment.
type Meta struct {
	Kind        string    `json:"kind,omitempty"` // e.g. "traces", "metrics", "crash"
	Created     time.Time `json:"created"`
	Attempts    int       `json:"attempts"`
	NextAttempt time.Time `json:"next_attempt"`
	LastError   string    `json:"last_error,omitempty"`
}

// Segment is a leased segment returned by Peek.
type Segment struct {
	ID   uint64
	Data []byte
	Meta Meta
}

type entry struct {
	seq    uint64
	size   int64
	meta   Meta
	leased bool
}

// Spool is an open spool directory.
type Spool struct {
	dir    string
	opts   Options
	mu     sync.Mutex
	items  []*entry // sorted by seq (oldest first)
	bySeq  map[uint64]*entry
	bytes  int64
	next   uint64
	closed bool
	stats  Stats
}

// Stats counts spool activity since Open.
type Stats struct {
	Files     int
	Bytes     int64
	Put       int64
	Acked     int64
	Nacked    int64
	Evicted   map[string]int64
	Recovered int // segments found on Open
	TempFiles int // partial temp files removed on Open
}

const (
	segExt   = ".seg"
	retryExt = ".retry"
	tmpPfx   = ".tmp-"
)

// Open opens (creating if needed) a spool in dir, recovers existing segments,
// removes partial temp files and orphan sidecars, and applies the caps.
func Open(dir string, opts Options) (*Spool, error) {
	opts.defaults()
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return nil, err
	}
	s := &Spool{dir: dir, opts: opts, bySeq: map[uint64]*entry{}, next: 1}
	s.stats.Evicted = map[string]int64{}
	des, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	retries := s.scan(des)
	s.loadSidecars(retries)
	sort.Slice(s.items, func(i, j int) bool { return s.items[i].seq < s.items[j].seq })
	for _, e := range s.items {
		s.bytes += e.size
	}
	s.stats.Recovered = len(s.items)
	s.mu.Lock()
	s.enforceLocked()
	s.mu.Unlock()
	return s, nil
}

// scan registers the segments in des, removes temp files, and returns the
// sequence numbers that have a sidecar.
func (s *Spool) scan(des []os.DirEntry) map[uint64]bool {
	retries := map[uint64]bool{}
	for _, de := range des {
		name := de.Name()
		switch {
		case strings.HasPrefix(name, tmpPfx):
			_ = os.Remove(filepath.Join(s.dir, name))
			s.stats.TempFiles++
		case strings.HasSuffix(name, segExt):
			s.addFound(de, name)
		case strings.HasSuffix(name, retryExt):
			if seq, err := strconv.ParseUint(strings.TrimSuffix(name, retryExt), 10, 64); err == nil {
				retries[seq] = true
			}
		}
	}
	return retries
}

// addFound registers a segment file found on Open.
func (s *Spool) addFound(de os.DirEntry, name string) {
	seq, err := strconv.ParseUint(strings.TrimSuffix(name, segExt), 10, 64)
	if err != nil {
		return
	}
	info, err := de.Info()
	if err != nil {
		return
	}
	e := &entry{seq: seq, size: info.Size(), meta: Meta{Created: info.ModTime()}}
	s.items = append(s.items, e)
	s.bySeq[seq] = e
	if seq >= s.next {
		s.next = seq + 1
	}
}

// loadSidecars reads the retry state of found segments and removes orphan
// sidecars. A corrupt sidecar leaves the segment at zero attempts.
func (s *Spool) loadSidecars(retries map[uint64]bool) {
	for seq := range retries {
		e, ok := s.bySeq[seq]
		if !ok {
			_ = os.Remove(s.path(seq, retryExt)) // orphan sidecar
			continue
		}
		b, err := os.ReadFile(s.path(seq, retryExt))
		if err != nil {
			continue
		}
		var m Meta
		if json.Unmarshal(b, &m) == nil {
			if m.Created.IsZero() {
				m.Created = e.meta.Created
			}
			e.meta = m
		}
	}
}

// Dir returns the spool directory.
func (s *Spool) Dir() string { return s.dir }

func (s *Spool) path(seq uint64, ext string) string {
	return filepath.Join(s.dir, fmt.Sprintf("%020d%s", seq, ext))
}

// Put stores data as a new segment of the given kind and returns its id. The
// caller may reuse data after Put returns.
func (s *Spool) Put(kind string, data []byte) (uint64, error) {
	if int64(len(data)) > s.opts.MaxBytes {
		return 0, ErrTooLarge
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return 0, ErrClosed
	}
	seq := s.next
	s.next++
	now := s.opts.Now()
	s.mu.Unlock()

	meta := Meta{Kind: kind, Created: now}
	// Sidecar first: a crash between the two renames leaves an orphan sidecar
	// (cleaned on Open), never a segment with the wrong kind.
	if kind != "" {
		if err := s.writeMeta(seq, meta); err != nil {
			return 0, err
		}
	}
	if err := writeAtomic(s.dir, s.path(seq, segExt), data, !s.opts.NoSync); err != nil {
		_ = os.Remove(s.path(seq, retryExt))
		return 0, err
	}
	_ = os.Chtimes(s.path(seq, segExt), now, now)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, ErrClosed
	}
	e := &entry{seq: seq, size: int64(len(data)), meta: meta}
	// Insert keeping seq order (concurrent Puts may finish out of order).
	i := sort.Search(len(s.items), func(i int) bool { return s.items[i].seq > seq })
	s.items = append(s.items, nil)
	copy(s.items[i+1:], s.items[i:])
	s.items[i] = e
	s.bySeq[seq] = e
	s.bytes += e.size
	s.stats.Put++
	s.enforceLocked()
	return seq, nil
}

// Peek leases and returns the oldest segment whose next attempt is due. It
// returns ErrEmpty when nothing is ready. The lease lasts until Ack or Nack.
func (s *Spool) Peek() (*Segment, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, ErrClosed
	}
	s.enforceLocked() // age out old segments even when nothing is Put
	now := s.opts.Now()
	var e *entry
	for _, it := range s.items {
		if !it.leased && !it.meta.NextAttempt.After(now) {
			e = it
			break
		}
	}
	if e == nil {
		s.mu.Unlock()
		return nil, ErrEmpty
	}
	e.leased = true
	seq, meta := e.seq, e.meta
	s.mu.Unlock()

	data, err := os.ReadFile(s.path(seq, segExt))
	if err != nil {
		// The file vanished (evicted concurrently or deleted externally).
		s.mu.Lock()
		s.removeLocked(seq)
		s.mu.Unlock()
		return nil, fmt.Errorf("spool: read segment %d: %w", seq, err)
	}
	return &Segment{ID: seq, Data: data, Meta: meta}, nil
}

// NextReady returns when the earliest unleased segment becomes ready, and
// false when the spool holds no unleased segments.
func (s *Spool) NextReady() (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var best time.Time
	found := false
	for _, it := range s.items {
		if it.leased {
			continue
		}
		if !found || it.meta.NextAttempt.Before(best) {
			best, found = it.meta.NextAttempt, true
		}
	}
	return best, found
}

// Ack deletes a leased segment after a successful upload.
func (s *Spool) Ack(id uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.bySeq[id]
	if !ok || !e.leased {
		return ErrNotFound
	}
	s.removeLocked(id)
	s.stats.Acked++
	return nil
}

// Nack releases a leased segment after a failed upload and schedules the next
// attempt with exponential backoff (BaseBackoff * 2^(attempts-1), capped at
// MaxBackoff). After MaxAttempts failures the segment is dropped as poison.
func (s *Spool) Nack(id uint64, cause error) error {
	s.mu.Lock()
	e, ok := s.bySeq[id]
	if !ok || !e.leased {
		s.mu.Unlock()
		return ErrNotFound
	}
	e.leased = false
	e.meta.Attempts++
	e.meta.NextAttempt = s.opts.Now().Add(Backoff(e.meta.Attempts, s.opts.BaseBackoff, s.opts.MaxBackoff))
	if cause != nil {
		msg := cause.Error()
		if len(msg) > maxLastErrorLen {
			msg = msg[:maxLastErrorLen]
		}
		e.meta.LastError = msg
	}
	s.stats.Nacked++
	if s.opts.MaxAttempts > 0 && e.meta.Attempts >= s.opts.MaxAttempts {
		s.removeLocked(id)
		s.evicted("poison", 1)
		s.mu.Unlock()
		return nil
	}
	defer s.mu.Unlock()
	return s.writeMeta(id, e.meta)
}

// Backoff returns base*2^(attempts-1) capped at maxBackoff.
func Backoff(attempts int, base, maxBackoff time.Duration) time.Duration {
	if attempts <= 0 {
		return 0
	}
	d := base
	for i := 1; i < attempts; i++ {
		d *= 2
		if d >= maxBackoff || d <= 0 {
			return maxBackoff
		}
	}
	return min(d, maxBackoff)
}

// Len returns the number of segments.
func (s *Spool) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.items)
}

// Bytes returns the total size of all segments.
func (s *Spool) Bytes() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bytes
}

// Stats returns a snapshot of the counters.
func (s *Spool) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.stats
	st.Files = len(s.items)
	st.Bytes = s.bytes
	st.Evicted = make(map[string]int64, len(s.stats.Evicted))
	for k, v := range s.stats.Evicted {
		st.Evicted[k] = v
	}
	return st
}

// Close marks the spool closed. Files stay on disk for the next Open.
func (s *Spool) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

// enforceLocked applies age, count and byte caps, oldest first. Leased
// segments are evicted too: the uploader's later Ack/Nack returns ErrNotFound.
func (s *Spool) enforceLocked() {
	now := s.opts.Now()
	cutoff := now.Add(-s.opts.MaxAge)
	n := 0
	for len(s.items) > 0 && s.items[0].meta.Created.Before(cutoff) {
		s.removeLocked(s.items[0].seq)
		n++
	}
	s.evicted("age", n)
	n = 0
	for len(s.items) > s.opts.MaxFiles {
		s.removeLocked(s.items[0].seq)
		n++
	}
	s.evicted("files", n)
	n = 0
	for s.bytes > s.opts.MaxBytes && len(s.items) > 0 {
		s.removeLocked(s.items[0].seq)
		n++
	}
	s.evicted("bytes", n)
}

func (s *Spool) evicted(reason string, n int) {
	if n == 0 {
		return
	}
	s.stats.Evicted[reason] += int64(n)
	if s.opts.OnEvict != nil {
		s.opts.OnEvict(reason, n)
	}
}

func (s *Spool) removeLocked(seq uint64) {
	e, ok := s.bySeq[seq]
	if !ok {
		return
	}
	delete(s.bySeq, seq)
	i := sort.Search(len(s.items), func(i int) bool { return s.items[i].seq >= seq })
	if i < len(s.items) && s.items[i].seq == seq {
		s.items = append(s.items[:i], s.items[i+1:]...)
	}
	s.bytes -= e.size
	_ = os.Remove(s.path(seq, segExt))
	_ = os.Remove(s.path(seq, retryExt))
}

func (s *Spool) writeMeta(seq uint64, m Meta) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return writeAtomic(s.dir, s.path(seq, retryExt), b, !s.opts.NoSync)
}

// writeAtomic writes data to a temp file in dir, optionally fsyncs it, and
// renames it to path.
func writeAtomic(dir, path string, data []byte, sync bool) error {
	f, err := os.CreateTemp(dir, tmpPfx+"*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	if _, err = f.Write(data); err != nil {
		return err
	}
	if sync {
		if err = f.Sync(); err != nil {
			return err
		}
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	return nil
}
