package crash

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/privacy"
)

// Report kinds.
const (
	KindPanic       = "panic"
	KindFatal       = "fatal"
	KindSignal      = "signal"
	KindUncleanExit = "unclean_exit"
	KindUnknown     = "unknown"
)

// Collect defaults (caps contract: 20 files / 20 MiB / 30 days).
const (
	DefaultFingerprintFrames       = 5
	DefaultMaxReports              = 20
	DefaultMaxBytes          int64 = 20 << 20
	DefaultMaxAge                  = 30 * 24 * time.Hour
	DefaultMaxRawBytes       int64 = 1 << 20
)

const (
	// maxOtherGroups bounds Report.Others.
	maxOtherGroups = 20
	// tempMaxAge is the age after which a temp file is not a write in progress.
	tempMaxAge = time.Minute
	// Preview limits.
	previewMessageLines = 3
	previewMaxFrames    = 15
	previewMaxGroups    = 8
)

// ReportSchemaVersion is bumped when the Report JSON changes incompatibly.
const ReportSchemaVersion = 1

// GoroutineGroup summarises non-crashing goroutines.
type GoroutineGroup struct {
	State    string `json:"state"`
	TopFrame string `json:"top_frame"` // top in-app function, else top function
	Count    int    `json:"count"`
}

// Report is a structured, scrubbed crash report. Everything except RawPath is
// safe to upload with crash consent; RawScrubbed is sent only when the user
// also agrees to include the full (scrubbed) text.
type Report struct {
	SchemaVersion int       `json:"schema_version"`
	SessionID     string    `json:"session_id"`
	Service       string    `json:"service"`
	PluginID      string    `json:"plugin_id,omitempty"`
	AppVersion    string    `json:"app_version"`
	Channel       string    `json:"channel,omitempty"`
	Commit        string    `json:"commit,omitempty"`
	GoVersion     string    `json:"go_version,omitempty"`
	OS            string    `json:"os"`
	Arch          string    `json:"arch"`
	CPUClass      string    `json:"cpu_class,omitempty"`
	MemClass      string    `json:"mem_class,omitempty"`
	PerfTier      string    `json:"perf_tier,omitempty"`
	StartTime     time.Time `json:"start_time"`
	EndTime       time.Time `json:"end_time"` // crash file (or marker) mtime
	Kind          string    `json:"kind"`
	ExitClass     string    `json:"exit_class"` // registry enum omniview.exit_class
	Message       string    `json:"message,omitempty"`
	Signal        string    `json:"signal,omitempty"`

	Crashed        *Goroutine       `json:"crashed,omitempty"`
	Others         []GoroutineGroup `json:"others,omitempty"`
	GoroutineCount int              `json:"goroutine_count"`
	Fingerprint    string           `json:"fingerprint"`
	FingerprintIn  []string         `json:"fingerprint_frames,omitempty"`
	Truncated      bool             `json:"truncated,omitempty"`
	RawScrubbed    string           `json:"raw_scrubbed,omitempty"`

	// RawPath is the local crash file; never serialised.
	RawPath string `json:"-"`
}

// CollectOptions configures Collect.
type CollectOptions struct {
	// CurrentSession is skipped (this process's own session).
	CurrentSession string
	// Scrubber scrubs messages and raw text. Default privacy.NewScrubber().
	Scrubber *privacy.Scrubber
	// InApp decides which frames are the application's. Default DefaultInApp.
	InApp func(function string) bool
	// FingerprintFrames is the number of in-app frames hashed. Default 5.
	FingerprintFrames int
	// Caps (contract: 20 files / 20 MiB / 30 days).
	MaxReports int
	MaxBytes   int64
	MaxAge     time.Duration
	// MaxRawBytes caps the crash text read per session. Default 1 MiB.
	MaxRawBytes int64
	// Now is the clock. Default time.Now.
	Now func() time.Time
	// Alive reports whether a pid is running. Default: OS check.
	Alive func(pid int) bool
}

func (o *CollectOptions) defaults() {
	if o.Scrubber == nil {
		o.Scrubber = privacy.NewScrubber()
	}
	if o.InApp == nil {
		o.InApp = DefaultInApp
	}
	if o.FingerprintFrames <= 0 {
		o.FingerprintFrames = DefaultFingerprintFrames
	}
	if o.MaxReports <= 0 {
		o.MaxReports = DefaultMaxReports
	}
	if o.MaxBytes <= 0 {
		o.MaxBytes = DefaultMaxBytes
	}
	if o.MaxAge <= 0 {
		o.MaxAge = DefaultMaxAge
	}
	if o.MaxRawBytes <= 0 {
		o.MaxRawBytes = DefaultMaxRawBytes
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Alive == nil {
		o.Alive = pidAlive
	}
}

type session struct {
	id      string
	meta    Meta
	crash   string // path, "" if missing
	stderr  string // path of the stderr tail, "" if missing
	size    int64
	marker  bool
	pid     int
	monitor int // crash monitor pid (monitor mode), 0 if none
	endTime time.Time
	bytes   int64 // all files of the session
}

// Collect finds sessions in dir that ended uncleanly, turns them into reports,
// cleans up sessions that ended cleanly, removes leftover temp files and
// enforces the caps (oldest first). Sessions whose process or crash monitor
// is still running are left alone. Reports stay on disk until Remove is
// called, so Collect is idempotent; reports are returned oldest first.
//
// If files of sessions that are cleaned up or evicted by the caps cannot be
// deleted, Collect returns the reports together with an error saying so.
func Collect(dir string, opts CollectOptions) ([]*Report, error) {
	opts.defaults()
	sessions, err := scanSessions(dir, &opts)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	pending, cleanErr := pendingSessions(dir, sessions, &opts)
	kept, capErr := enforceCaps(dir, pending, &opts)
	reports := make([]*Report, 0, len(kept))
	for _, s := range kept {
		r, buildErr := buildReport(s, &opts)
		if buildErr != nil {
			continue
		}
		reports = append(reports, r)
	}
	if err = errors.Join(cleanErr, capErr); err != nil {
		return reports, fmt.Errorf("crash: collect: %w", err)
	}
	return reports, nil
}

// scanSessions groups the files in dir by session and removes stale temp files.
func scanSessions(dir string, opts *CollectOptions) (map[string]*session, error) {
	des, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	sessions := map[string]*session{}
	for _, de := range des {
		info, infoErr := de.Info()
		if infoErr != nil {
			continue
		}
		name := de.Name()
		full := filepath.Join(dir, name)
		if strings.HasPrefix(name, ".tmp-") {
			if opts.Now().Sub(info.ModTime()) > tempMaxAge { // not a write in progress
				_ = os.Remove(full)
			}
			continue
		}
		ext := filepath.Ext(name)
		id := strings.TrimSuffix(name, ext)
		if !validID(id) {
			continue
		}
		s, ok := sessions[id]
		if !ok {
			s = &session{id: id}
		}
		if s.add(ext, full, info) && !ok {
			sessions[id] = s
		}
	}
	return sessions, nil
}

// add records one file of the session. It reports whether ext is a session file.
func (s *session) add(ext, full string, info os.FileInfo) bool {
	switch ext {
	case extMeta:
		s.bytes += info.Size()
		if b, err := os.ReadFile(full); err == nil {
			_ = json.Unmarshal(b, &s.meta)
		}
	case extCrash:
		s.crash, s.size, s.endTime = full, info.Size(), info.ModTime()
		s.bytes += info.Size()
	case extStderr:
		s.stderr = full
		s.bytes += info.Size()
	case extMarker:
		s.marker = true
		s.pid, s.monitor = readMarker(full)
		if s.endTime.IsZero() {
			s.endTime = info.ModTime()
		}
	default:
		return false
	}
	return true
}

// pendingSessions returns the sessions that ended uncleanly, skipping running
// ones and removing the leftovers of clean shutdowns.
func pendingSessions(dir string, sessions map[string]*session, opts *CollectOptions) ([]*session, error) {
	var pending []*session
	var errs []error
	running := func(pid int) bool { return pid > 0 && pid != os.Getpid() && opts.Alive(pid) }
	for id, s := range sessions {
		if id == opts.CurrentSession {
			continue
		}
		// A marker whose pid is alive is a running session (a live plugin or
		// a second instance), or one whose crash monitor is still storing the
		// crash text. Our own pid with another session id is a stale marker
		// from an earlier process that had the same pid.
		if s.marker && (running(s.pid) || running(s.monitor)) {
			continue
		}
		if s.size == 0 && !s.marker {
			// Clean shutdown leftovers. A starting session is never seen
			// here: its marker is written before any other file.
			if err := removeSession(dir, id); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		pending = append(pending, s)
	}
	return pending, errors.Join(errs...)
}

// enforceCaps removes the oldest sessions beyond the age, count and size caps
// and returns the rest, oldest first, with any deletion errors. A session
// that could not be deleted is not reported (it is beyond the caps); the
// error says the caps are not enforced on disk.
func enforceCaps(dir string, pending []*session, opts *CollectOptions) ([]*session, error) {
	sort.Slice(pending, func(i, j int) bool { return sessionTime(pending[i]).Before(sessionTime(pending[j])) })
	cutoff := opts.Now().Add(-opts.MaxAge)
	var errs []error
	evict := func(s *session) {
		if err := removeSession(dir, s.id); err != nil {
			errs = append(errs, err)
		}
	}
	var kept []*session
	for _, s := range pending {
		if sessionTime(s).Before(cutoff) {
			evict(s)
			continue
		}
		kept = append(kept, s)
	}
	for len(kept) > opts.MaxReports {
		evict(kept[0])
		kept = kept[1:]
	}
	var total int64
	for _, s := range kept {
		total += s.bytes
	}
	for total > opts.MaxBytes && len(kept) > 0 {
		total -= kept[0].bytes
		evict(kept[0])
		kept = kept[1:]
	}
	return kept, errors.Join(errs...)
}

func sessionTime(s *session) time.Time {
	if !s.meta.StartTime.IsZero() {
		return s.meta.StartTime
	}
	return s.endTime
}

// Remove deletes every file of a session (after upload or dismissal).
func Remove(dir, sessionID string) error {
	if !validID(sessionID) {
		return fmt.Errorf("crash: invalid session id %q", sessionID)
	}
	return removeSession(dir, sessionID)
}

// removeSession deletes every file of a session. Missing files are fine; any
// other failure is returned after all files have been tried.
func removeSession(dir, id string) error {
	var errs []error
	for _, ext := range []string{extCrash, extStderr, extMeta, extMarker} {
		if err := os.Remove(filepath.Join(dir, id+ext)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func buildReport(s *session, o *CollectOptions) (*Report, error) {
	m := s.meta
	r := &Report{
		SchemaVersion: ReportSchemaVersion,
		SessionID:     s.id,
		Service:       m.Service,
		PluginID:      m.PluginID,
		AppVersion:    m.AppVersion,
		Channel:       m.Channel,
		Commit:        m.Commit,
		GoVersion:     m.GoVersion,
		OS:            m.OS,
		Arch:          m.Arch,
		CPUClass:      m.CPUClass,
		MemClass:      m.MemClass,
		PerfTier:      m.PerfTier,
		StartTime:     m.StartTime,
		EndTime:       s.endTime.UTC(),
		RawPath:       s.crash,
	}
	if s.size == 0 {
		r.Kind = KindUncleanExit
		r.ExitClass = KindUnknown
		r.Fingerprint = fingerprint(r.Service, KindUncleanExit, "", nil)
		return r, nil
	}
	f, err := os.Open(s.crash)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, min(s.size, o.MaxRawBytes))
	n, _ := io.ReadFull(f, buf)
	buf = buf[:n]
	r.Truncated = s.size > int64(n)
	text := string(buf)

	p := Parse(text, o.InApp)
	r.Kind = p.Kind
	r.ExitClass = exitClass(p.Kind)
	r.Message = o.Scrubber.Scrub(p.Message)
	r.Signal = o.Scrubber.Scrub(p.Signal)
	r.GoroutineCount = 0
	for _, g := range p.Goroutines {
		if g.ID >= 0 {
			r.GoroutineCount++
		}
	}
	if p.Crashed >= 0 {
		g := scrubFiles(p.Goroutines[p.Crashed], o.Scrubber)
		r.Crashed = &g
	}
	groups := map[[2]string]int{}
	for i, g := range p.Goroutines {
		if i == p.Crashed || g.ID < 0 {
			continue
		}
		groups[[2]string{g.State, topFrame(g)}]++
	}
	for k, c := range groups {
		r.Others = append(r.Others, GoroutineGroup{State: k[0], TopFrame: k[1], Count: c})
	}
	sort.Slice(r.Others, func(i, j int) bool {
		if r.Others[i].Count != r.Others[j].Count {
			return r.Others[i].Count > r.Others[j].Count
		}
		return r.Others[i].TopFrame+r.Others[i].State < r.Others[j].TopFrame+r.Others[j].State
	})
	if len(r.Others) > maxOtherGroups {
		r.Others = r.Others[:maxOtherGroups]
	}
	var frames []Frame
	if r.Crashed != nil {
		frames = r.Crashed.Frames
	}
	r.FingerprintIn = fingerprintFrames(frames, o.FingerprintFrames)
	r.Fingerprint = fingerprint(r.Service, r.Kind, throwSite(r.Kind, frames), r.FingerprintIn)
	var cut bool
	r.RawScrubbed, cut = o.Scrubber.ScrubTruncated(text)
	r.Truncated = r.Truncated || cut
	if s.stderr != "" {
		r.AttachStderrTail(readTail(s.stderr, StderrTailBytes), o.Scrubber)
	}
	return r, nil
}

// readTail returns at most the last limit bytes of the file at path ("" on error).
func readTail(path string, limit int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return ""
	}
	off := max(fi.Size()-limit, 0)
	buf := make([]byte, fi.Size()-off)
	n, _ := f.ReadAt(buf, off)
	return string(buf[:n])
}

// scrubFiles returns g with its frames' file base names scrubbed (a base name
// can still carry a user or host name). Function names are code identifiers
// and stay as they are. g's frames are copied, not changed.
func scrubFiles(g Goroutine, s *privacy.Scrubber) Goroutine {
	g.Frames = append([]Frame(nil), g.Frames...)
	for i := range g.Frames {
		g.Frames[i].File = s.Scrub(g.Frames[i].File)
	}
	if g.CreatedBy != nil {
		cb := *g.CreatedBy
		cb.File = s.Scrub(cb.File)
		g.CreatedBy = &cb
	}
	return g
}

// exitClass maps a report kind to the registry enum omniview.exit_class.
func exitClass(kind string) string {
	switch kind {
	case KindPanic, KindFatal, KindSignal:
		return kind
	default:
		return KindUnknown
	}
}

func topFrame(g Goroutine) string {
	for _, f := range g.Frames {
		if f.InApp {
			return f.Function
		}
	}
	if len(g.Frames) > 0 {
		return g.Frames[0].Function
	}
	return ""
}

var (
	reClosure = regexp.MustCompile(`\.(func|gowrap|deferwrap)\d+`)
)

// NormalizeFunction removes compiler-assigned numbering that changes when
// unrelated code moves: closure and wrapper indices (main.f.func3 -> main.f.func).
func NormalizeFunction(fn string) string { return reClosure.ReplaceAllString(fn, ".$1") }

// fingerprintFrames picks the top n in-app frames (falling back to non-runtime
// frames, then any frames) and normalises their function names.
func fingerprintFrames(frames []Frame, n int) []string {
	pick := func(keep func(Frame) bool) []string {
		var out []string
		for _, f := range frames {
			if keep(f) {
				out = append(out, NormalizeFunction(f.Function))
				if len(out) == n {
					break
				}
			}
		}
		return out
	}
	if out := pick(func(f Frame) bool { return f.InApp }); len(out) > 0 {
		return out
	}
	if out := pick(func(f Frame) bool {
		pkg := PackagePath(f.Function)
		return pkg != "runtime" && !strings.HasPrefix(pkg, "internal/") && f.Function != "panic"
	}); len(out) > 0 {
		return out
	}
	return pick(func(Frame) bool { return true })
}

// throwSite identifies where the runtime threw a fatal error: the throw
// function and the runtime function that called it (for example
// "internal/sync.fatal|internal/sync.(*Mutex).unlockSlow"). It stands in for
// the fatal message, which the crash output does not contain (see Parse) and
// which would otherwise be the natural discriminator. Panic values are user
// data and never take part in the fingerprint.
func throwSite(kind string, frames []Frame) string {
	if kind != KindFatal || len(frames) == 0 || !isFatalFunc(frames[0].Function) {
		return ""
	}
	site := NormalizeFunction(frames[0].Function)
	if len(frames) > 1 && !frames[1].InApp {
		site += "|" + NormalizeFunction(frames[1].Function)
	}
	return site
}

// AttachStderrTail fills in a missing fatal message from the tail of the
// crashed process's stderr (the host keeps the last lines of every plugin's
// stderr; the host's own stderr can be redirected to a capped log file). It
// only applies to fatal reports. The message is scrubbed; the fingerprint
// does not change.
func (r *Report) AttachStderrTail(tail string, s *privacy.Scrubber) {
	if r.Kind != KindFatal || r.Message != "" || tail == "" {
		return
	}
	if s == nil {
		s = privacy.NewScrubber()
	}
	lines := strings.Split(strings.ReplaceAll(tail, "\r\n", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if msg, ok := strings.CutPrefix(strings.TrimSpace(lines[i]), "fatal error: "); ok {
			r.Message = s.Scrub(msg)
			return
		}
	}
}

// fingerprint is the first 16 hex chars of SHA-256 over the service, kind,
// normalised fatal message and normalised function names. Line numbers,
// addresses, argument values and closure numbers are excluded, so the same
// bug keeps its fingerprint across builds.
func fingerprint(service, kind, fatal string, frames []string) string {
	h := sha256.New()
	fmt.Fprintf(h, "v1\n%s\n%s\n%s\n", service, kind, fatal)
	for _, f := range frames {
		h.Write([]byte(f))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// Preview renders what the user sees before agreeing to send a report.
func (r *Report) Preview() string {
	var b strings.Builder
	r.previewHeader(&b)
	r.previewWhat(&b)
	r.previewCrashed(&b)
	r.previewOthers(&b)
	fmt.Fprintf(&b, "\nFingerprint: %s\n", r.Fingerprint)
	b.WriteString("Included: versions, OS and machine class, the crash message and function names with file\n" +
		"base names (no directories). Paths, e-mail addresses, IPs, tokens and cluster names were\n" +
		"replaced with placeholders such as <user> and <eks-cluster>. (* marks Omniview code.)\n")
	return b.String()
}

func (r *Report) previewHeader(b *strings.Builder) {
	fmt.Fprintf(b, "Crash report for %s %s",
		nonEmpty(r.Service, "omniview"), nonEmpty(r.AppVersion, "(unknown version)"))
	if r.PluginID != "" {
		fmt.Fprintf(b, " (plugin %s)", r.PluginID)
	}
	b.WriteString("\n")
	fmt.Fprintf(b, "Machine: %s/%s, %s, %s, tier %s\n", r.OS, r.Arch,
		nonEmpty(r.CPUClass, "?"), nonEmpty(r.MemClass, "?"), nonEmpty(r.PerfTier, "?"))
	if !r.StartTime.IsZero() {
		fmt.Fprintf(b, "Session started: %s", r.StartTime.UTC().Format(time.RFC3339))
		if !r.EndTime.IsZero() && r.EndTime.After(r.StartTime) {
			fmt.Fprintf(b, ", ended after %s", r.EndTime.Sub(r.StartTime).Round(time.Second))
		}
		b.WriteString("\n")
	}
}

func (r *Report) previewWhat(b *strings.Builder) {
	if r.Kind == KindUncleanExit {
		b.WriteString("What happened: the app stopped without shutting down cleanly and left no Go crash output\n" +
			"(it may have been force-quit, killed for memory, lost power, or crashed in native code).\n")
		return
	}
	fmt.Fprintf(b, "What happened: %s", r.Kind)
	if r.Message != "" {
		fmt.Fprintf(b, ": %s", firstLines(r.Message, previewMessageLines))
	}
	b.WriteString("\n")
	if r.Signal != "" {
		fmt.Fprintf(b, "Signal: %s\n", r.Signal)
	}
}

func (r *Report) previewCrashed(b *strings.Builder) {
	if r.Crashed == nil {
		return
	}
	fmt.Fprintf(b, "\nCrashed goroutine %d [%s]:\n", r.Crashed.ID, r.Crashed.State)
	for i, f := range r.Crashed.Frames {
		if i == previewMaxFrames {
			fmt.Fprintf(b, "  ... %d more frames\n", len(r.Crashed.Frames)-previewMaxFrames)
			break
		}
		mark := " "
		if f.InApp {
			mark = "*"
		}
		loc := ""
		if f.File != "" {
			loc = fmt.Sprintf("  %s:%d", f.File, f.Line)
		}
		fmt.Fprintf(b, " %s %s%s\n", mark, f.Function, loc)
	}
	if r.Crashed.CreatedBy != nil {
		fmt.Fprintf(b, "   created by %s\n", r.Crashed.CreatedBy.Function)
	}
}

func (r *Report) previewOthers(b *strings.Builder) {
	if len(r.Others) == 0 {
		return
	}
	fmt.Fprintf(b, "\nOther goroutines (%d):\n", r.GoroutineCount-1)
	for i, g := range r.Others {
		if i == previewMaxGroups {
			fmt.Fprintf(b, "  ... %d more groups\n", len(r.Others)-previewMaxGroups)
			break
		}
		fmt.Fprintf(b, "  %3d x %s [%s]\n", g.Count, nonEmpty(g.TopFrame, "?"), g.State)
	}
}

func nonEmpty(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func firstLines(s string, n int) string {
	lines := strings.SplitN(s, "\n", n+1)
	if len(lines) > n {
		lines = append(lines[:n], "...")
	}
	return strings.Join(lines, "\n  ")
}
