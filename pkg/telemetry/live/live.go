// Package live holds the telemetry settings the host sends a running plugin
// through the SetTelemetryConfig lifecycle RPC (plan 03 section 2.4): the
// consent level, sampling, log level, profiling grant and the in-memory
// pseudonym key. Settings apply atomically and an older generation never
// replaces a newer one.
package live

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/privacy"
)

// CapabilityV2 is the telemetry capability a plugin built on this SDK reports
// in its SetTelemetryConfig acknowledgement.
const CapabilityV2 = "telemetry.v2"

// Diagnostics schema 2 features, one capability each so a host can check them
// one by one.
const (
	CapabilityExemplars    = "telemetry.exemplars"
	CapabilityExpHistogram = "telemetry.exp_histogram"
)

// LogLevel is the lowest log severity the host asks the plugin to emit; empty
// leaves the plugin's own choice.
type LogLevel string

// Log levels.
const (
	LogLevelDefault LogLevel = ""
	LogLevelDebug   LogLevel = "debug"
	LogLevelInfo    LogLevel = "info"
	LogLevelWarn    LogLevel = "warn"
	LogLevelError   LogLevel = "error"
)

// ProfilingMode says whether the plugin may run its profiler.
type ProfilingMode string

// Profiling modes.
const (
	ProfilingOff    ProfilingMode = "off"
	ProfilingCohort ProfilingMode = "cohort"
	ProfilingWindow ProfilingMode = "window"
)

// Sampling bounds local span volume. Zero values mean the SDK defaults.
type Sampling struct {
	RootRatePerName float64
	SlowThreshold   time.Duration
	KeepErrors      bool
}

// Profiling is the host's profiling grant.
type Profiling struct {
	Mode         ProfilingMode
	Deadline     time.Time
	MutexBlock   bool
	SpanIDLabels bool
}

// Active reports whether the grant allows profiling at now: a cohort grant
// always does, and a window grant only before its deadline.
func (p Profiling) Active(now time.Time) bool {
	switch p.Mode {
	case ProfilingCohort:
		return true
	case ProfilingWindow:
		return !p.Deadline.IsZero() && now.Before(p.Deadline)
	case ProfilingOff:
		return false
	default:
		return false
	}
}

// Config is one generation of the host's settings, without the key.
type Config struct {
	Generation        uint64
	Level             privacy.Level
	Sampling          Sampling
	LogLevel          LogLevel
	Profiling         Profiling
	DiagMetricBudget  uint32
	DiagSchemaVersion uint32
}

// ErrInvalidConfig reports a config the state refused; nothing changed.
var ErrInvalidConfig = errors.New("live: invalid telemetry config")

// State is the plugin's current telemetry settings. The zero value is not
// usable; use New. A State is safe for concurrent use.
type State struct {
	publish sync.Mutex
	mu      sync.Mutex
	cfg     Config
	applied bool
	pseudo  *privacy.Pseudonymizer
	nextSub int
	subs    map[int]func(Config)
	hostRef func(string, string) string
}

// New returns a State at level until the host sends a config. An invalid
// level falls back to the default level.
func New(level privacy.Level) *State {
	if !level.Valid() {
		level = privacy.DefaultLevel
	}
	return &State{cfg: Config{Level: level}, subs: map[int]func(Config){}}
}

// Apply installs cfg and key when cfg.Generation is newer than the applied
// one. It returns the generation in force and whether cfg was applied. A key
// must be empty or privacy.KeySize bytes; it is copied and kept in memory only.
// Subscribers run after the change, outside the lock, in no set order; a
// subscriber that needs the latest settings reads the State, because two
// Apply calls can finish in either order.
func (s *State) Apply(cfg Config, key []byte) (uint64, bool, error) {
	if !cfg.Level.Valid() {
		return s.Generation(), false, fmt.Errorf("%w: level %q", ErrInvalidConfig, cfg.Level)
	}
	var pseudo *privacy.Pseudonymizer
	if len(key) > 0 {
		p, err := privacy.NewPseudonymizer(key)
		if err != nil {
			return s.Generation(), false, fmt.Errorf("%w: %w", ErrInvalidConfig, err)
		}
		pseudo = p
	}
	s.publish.Lock()
	s.mu.Lock()
	if s.applied && cfg.Generation <= s.cfg.Generation {
		gen := s.cfg.Generation
		s.mu.Unlock()
		s.publish.Unlock()
		return gen, false, nil
	}
	s.cfg, s.applied, s.pseudo = cfg, true, pseudo
	subs := make([]func(Config), 0, len(s.subs))
	for _, fn := range s.subs {
		subs = append(subs, fn)
	}
	s.mu.Unlock()
	s.publish.Unlock()
	for _, fn := range subs {
		fn(cfg)
	}
	return cfg.Generation, true, nil
}

// PublishLocal runs commit only while local retention remains allowed for
// generation. Apply cannot revoke consent during commit, but telemetry readers
// stay independent of disk I/O. Prepare data beforehand; commit must not call
// Apply or PublishLocal.
func (s *State) PublishLocal(generation uint64, commit func()) {
	s.publish.Lock()
	defer s.publish.Unlock()
	cfg := s.Config()
	if cfg.Generation == generation && cfg.Level.AtLeast(privacy.LevelLocal) {
		commit()
	}
}

// Generation is the applied generation; zero before the first config.
func (s *State) Generation() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.Generation
}

// Config returns the settings in force.
func (s *State) Config() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

// Level returns the consent level in force.
func (s *State) Level() privacy.Level {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.Level
}

// BindHostRef installs the process-scoped host callback for keyless plugins.
func (s *State) BindHostRef(ref func(string, string) string) {
	s.mu.Lock()
	s.hostRef = ref
	s.mu.Unlock()
}

// Ref returns a local pseudonym or "" when unavailable. Without a key a
// negotiated callback may take up to 100 ms; call it outside hot loops.
func (s *State) Ref(kind, value string) string {
	s.mu.Lock()
	p, ref, level, gen := s.pseudo, s.hostRef, s.cfg.Level, s.cfg.Generation
	s.mu.Unlock()
	if !level.AtLeast(privacy.LevelLocal) {
		return ""
	}
	if p != nil {
		return p.RefKind(kind, value)
	}
	if ref != nil {
		if result := ref(kind, value); gen == s.Generation() {
			return result
		}
	}
	return ""
}

// OnChange calls fn with every config applied from now on. The returned
// function stops the calls.
func (s *State) OnChange(fn func(Config)) func() {
	s.mu.Lock()
	id := s.nextSub
	s.nextSub++
	s.subs[id] = fn
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		delete(s.subs, id)
		s.mu.Unlock()
	}
}
