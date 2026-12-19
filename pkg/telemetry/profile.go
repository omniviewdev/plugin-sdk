package telemetry

import (
	"context"
	"log/slog"
	"runtime"
	"runtime/debug"
	"runtime/pprof"
	"sync"
	"sync/atomic"
	"time"

	"github.com/grafana/pyroscope-go"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/errclass"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/live"
)

// PhaseLabel is the pprof label Phase sets. The host receiver keeps this label
// and SpanNameLabel, and drops all others.
const PhaseLabel = "omniview.profile.phase"

// ProfilePhase is a member of the closed omniview.profile.phase enum. A phase
// names a kind of work, never a request, resource or connection.
type ProfilePhase uint8

// Profile phases. An unknown value is profiled as PhaseOther.
const (
	PhaseOther ProfilePhase = iota
	PhaseConnect
	PhaseAuth
	PhaseList
	PhaseGet
	PhaseWatch
	PhaseSync
	PhaseDecode
	PhaseEncode
	PhaseExec

	phaseCount
)

//nolint:gochecknoglobals // immutable name table
var phaseNames = [phaseCount]string{
	"other", "connect", "auth", "list", "get", "watch", "sync", "decode", "encode", "exec",
}

// String returns the registry value of the phase.
func (p ProfilePhase) String() string {
	if p < phaseCount {
		return phaseNames[p]
	}
	return phaseNames[PhaseOther]
}

// profileTagCount is the most tags profileTags returns.
const profileTagCount = 4

// maxNamedLabelSets bounds the cached label sets per phase that also carry a
// span_name. Span names are static, so the bound is a guard, not a limit
// callers meet. Past it, a phase runs with its phase label only.
const maxNamedLabelSets = 32

// phaseLabelSets holds the label sets for one phase. The contexts are built
// once; Phase never builds one on the hot path.
type phaseLabelSets struct {
	// phaseOnly carries the phase label alone.
	phaseOnly context.Context
	// named maps a span_name to a context with both labels. It is replaced
	// whole on insert (copy on write), so readers take no lock.
	named atomic.Pointer[map[string]context.Context]
	mu    sync.Mutex
}

//nolint:gochecknoglobals // immutable after init; the point is to precompute
var phaseSets [phaseCount]phaseLabelSets

//nolint:gochecknoglobals // process-wide switch, set by the profile controller
var profileLabelsOn atomic.Bool

func init() { //nolint:gochecknoinits // precomputes the label sets
	for p := range phaseSets {
		phaseSets[p].phaseOnly = pprof.WithLabels(context.Background(),
			pprof.Labels(PhaseLabel, phaseNames[p]))
	}
}

func (s *phaseLabelSets) labels(phase ProfilePhase, spanName string) context.Context {
	if spanName == "" {
		return s.phaseOnly
	}
	if m := s.named.Load(); m != nil {
		if c, ok := (*m)[spanName]; ok {
			return c
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var cur map[string]context.Context
	if m := s.named.Load(); m != nil {
		cur = *m
	}
	if c, ok := cur[spanName]; ok {
		return c
	}
	if len(cur) >= maxNamedLabelSets {
		return s.phaseOnly
	}
	next := make(map[string]context.Context, len(cur)+1)
	for k, v := range cur {
		next[k] = v
	}
	c := pprof.WithLabels(context.Background(),
		pprof.Labels(PhaseLabel, phaseNames[phase], SpanNameLabel, spanName))
	next[spanName] = c
	s.named.Store(&next)
	return c
}

// Phase runs fn with the pprof labels omniview.profile.phase=phase and, when
// ctx comes from a local root span, span_name=<that span's name>. The labels
// mark every CPU and allocation sample taken on this goroutine (and on
// goroutines fn starts) while fn runs. They are restored when fn returns or
// panics.
//
// Phase sets labels only while the profiler runs. Otherwise it calls fn and
// does nothing more. Label sets are precomputed, so Phase does not allocate.
// fn receives ctx unchanged: it does not carry the phase label, so a nested
// pprof.Do inside fn drops the phase label from ctx-derived label sets.
func Phase(ctx context.Context, phase ProfilePhase, fn func(context.Context)) {
	if !profileLabelsOn.Load() {
		fn(ctx)
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if phase >= phaseCount {
		phase = PhaseOther
	}
	spanName, _ := pprof.Label(ctx, SpanNameLabel)
	pprof.SetGoroutineLabels(phaseSets[phase].labels(phase, spanName))
	defer pprof.SetGoroutineLabels(ctx)
	fn(ctx)
}

// Window-mode runtime sampling, from plan 03 section 2.10.
const (
	windowMutexFraction = 10
	windowBlockRate     = int(100 * time.Microsecond / time.Nanosecond)
)

// profilerHandle is the part of *pyroscope.Profiler the controller uses.
type profilerHandle interface{ Stop() error }

// profileController starts and stops the pyroscope profiler to follow the
// host's grant. A COHORT grant keeps it on. A WINDOW grant keeps it on until
// the grant's deadline, then stops it without any message from the host, so a
// lost stop message cannot leave the profiler running. An OFF grant stops it.
// With no grant yet (an old or slow host), the spawn-time env decides.
type profileController struct {
	cfg      Config
	clientID string
	state    *live.State
	start    func(pyroscope.Config) (profilerHandle, error)
	now      func() time.Time

	mu          sync.Mutex
	running     profilerHandle
	runningMB   bool
	timer       *time.Timer
	closed      bool
	unsubscribe func()
}

func newProfileController(cfg Config, clientID string, state *live.State) *profileController {
	c := &profileController{
		cfg: cfg, clientID: clientID, state: state,
		start: func(pc pyroscope.Config) (profilerHandle, error) { return pyroscope.Start(pc) },
		now:   time.Now,
	}
	if state != nil {
		c.unsubscribe = state.OnChange(func(live.Config) {
			if err := c.reconcile(); err != nil {
				logProfilerError("profiler change failed", err)
			}
		})
	}
	return c
}

// desired reports whether the profiler should run, whether it samples mutex
// and block events, and when the grant ends (zero for no end).
func (c *profileController) desired(now time.Time) (bool, bool, time.Time) {
	if c.state == nil {
		return c.cfg.Profiling, false, time.Time{}
	}
	st := c.state.Config()
	if st.Generation == 0 {
		return c.cfg.Profiling, false, time.Time{}
	}
	g := st.Profiling
	switch {
	case !g.Active(now):
		return false, false, time.Time{}
	case g.Mode == live.ProfilingWindow:
		return true, g.MutexBlock, g.Deadline
	default:
		return true, false, time.Time{}
	}
}

// logProfilerError logs a profiler failure. The raw error can carry paths and
// URLs, so it goes to Debug and Warn carries only its class.
func logProfilerError(msg string, err error) {
	slog.Debug("telemetry: "+msg, "error", err)
	slog.Warn("telemetry: "+msg, "error.type", errclass.Classify(err).ErrorType)
}

// reconcile moves the profiler to what the grant allows now, and arms a timer
// for the grant's deadline.
func (c *profileController) reconcile() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	now := c.now()
	run, mutexBlock, deadline := c.desired(now)
	if !run {
		return c.stopLocked()
	}
	if c.running != nil && c.runningMB != mutexBlock {
		if err := c.stopLocked(); err != nil {
			return err
		}
	}
	if c.running == nil {
		if err := c.startLocked(mutexBlock); err != nil {
			return err
		}
	}
	if !deadline.IsZero() {
		c.timer = time.AfterFunc(deadline.Sub(now), func() {
			if err := c.reconcile(); err != nil {
				logProfilerError("profiler stop at deadline failed", err)
			}
		})
	}
	return nil
}

func (c *profileController) startLocked(mutexBlock bool) error {
	pc, ok := profilerConfig(c.cfg, c.clientID)
	if !ok {
		return nil
	}
	if mutexBlock {
		pc.ProfileTypes = append(pc.ProfileTypes,
			pyroscope.ProfileMutexCount, pyroscope.ProfileMutexDuration,
			pyroscope.ProfileBlockCount, pyroscope.ProfileBlockDuration)
		runtime.SetMutexProfileFraction(windowMutexFraction)
		runtime.SetBlockProfileRate(windowBlockRate)
	}
	h, err := c.start(pc)
	if err != nil {
		resetMutexBlock(mutexBlock)
		return err
	}
	c.running, c.runningMB = h, mutexBlock
	profileLabelsOn.Store(true)
	return nil
}

func resetMutexBlock(on bool) {
	if on {
		runtime.SetMutexProfileFraction(0)
		runtime.SetBlockProfileRate(0)
	}
}

func (c *profileController) stopLocked() error {
	if c.running == nil {
		return nil
	}
	err := c.running.Stop()
	c.running = nil
	profileLabelsOn.Store(false)
	resetMutexBlock(c.runningMB)
	c.runningMB = false
	return err
}

// Close stops the profiler and the controller's follow of the grant. It is safe
// to call more than once.
func (c *profileController) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	if c.unsubscribe != nil {
		c.unsubscribe()
	}
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	return c.stopLocked()
}

// profileTags returns the pyroscope tags: service_version,
// omniview_host_version and omniview_sdk_version, plus omniview_client_id when
// the host gave one. A tag with no value is left out. The host receiver
// enforces its own allow-list on them.
func profileTags(cfg Config, clientID string) map[string]string {
	tags := make(map[string]string, profileTagCount)
	if cfg.ServiceVersion != "" {
		tags["service_version"] = cfg.ServiceVersion
	}
	if cfg.HostVersion != "" {
		tags["omniview_host_version"] = cfg.HostVersion
	}
	if v := sdkVersion(); v != "" {
		tags["omniview_sdk_version"] = v
	}
	if clientID != "" {
		tags["omniview_client_id"] = clientID
	}
	return tags
}

// sdkVersion is the module version of this SDK in the plugin's build, or ""
// for a build that does not record it (a main module build or a test binary).
func sdkVersion() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	const module = "github.com/omniviewdev/plugin-sdk"
	if bi.Main.Path == module {
		return ""
	}
	for _, d := range bi.Deps {
		if d.Path == module {
			if d.Replace != nil {
				return d.Replace.Version
			}
			return d.Version
		}
	}
	return ""
}
