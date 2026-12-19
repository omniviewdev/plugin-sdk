package telemetry

import (
	"math"
	"sync"
)

// unknownName is the String value of a value outside its enum.
const unknownName = "unknown"

// Readiness is how ready the plugin is to do useful work.
type Readiness uint8

// Readiness values. The order is the severity order: the worst active reason
// decides the value reported.
const (
	// ReadinessStarting is the state until the SDK or the plugin calls SetReady.
	ReadinessStarting Readiness = iota
	// ReadinessReady means no reason is active.
	ReadinessReady
	// ReadinessDegraded means the plugin works with reduced function.
	ReadinessDegraded
	// ReadinessFailing means the plugin cannot do its main work.
	ReadinessFailing
)

// String returns the lowercase name used in logs and docs.
func (r Readiness) String() string {
	switch r {
	case ReadinessStarting:
		return "starting"
	case ReadinessReady:
		return "ready"
	case ReadinessDegraded:
		return "degraded"
	case ReadinessFailing:
		return "failing"
	default:
		return unknownName
	}
}

// HealthCode is the closed set of health reasons (plan 03 section 2.11). It
// never carries free text, so a reason cannot leak data.
type HealthCode uint8

// Health reason codes.
const (
	HealthAuthFailed HealthCode = iota
	HealthEndpointUnreachable
	HealthSyncBacklog
	HealthQueueOverflow
	HealthPanicRecovered
	HealthQuotaExceeded
	HealthDependencyMissing
	HealthConfigInvalid

	healthCodeCount
)

//nolint:gochecknoglobals // immutable name table
var healthCodeNames = [healthCodeCount]string{
	"auth_failed", "endpoint_unreachable", "sync_backlog", "queue_overflow",
	"panic_recovered", "quota_exceeded", "dependency_missing", "config_invalid",
}

// String returns the registry name of the code, or "unknown".
func (c HealthCode) String() string {
	if c < healthCodeCount {
		return healthCodeNames[c]
	}
	return unknownName
}

// HealthScope says how wide a reason is. It is never an ID.
type HealthScope uint8

// Health scopes.
const (
	// HealthScopePlugin affects the whole plugin.
	HealthScopePlugin HealthScope = iota
	// HealthScopeConnection affects one or more connections.
	HealthScopeConnection

	healthScopeCount
)

// String returns "plugin", "connection" or "unknown".
func (s HealthScope) String() string {
	switch s {
	case HealthScopePlugin:
		return "plugin"
	case HealthScopeConnection:
		return "connection"
	case healthScopeCount:
		return unknownName
	default:
		return unknownName
	}
}

// HealthReason is one active reason in a HealthSnapshot.
type HealthReason struct {
	Code  HealthCode
	Scope HealthScope
	// Count is the number of reports since the reason last cleared.
	Count uint32
	// Failing is true when the reason came from Fail and not from Degrade.
	Failing bool
}

// HealthSnapshot is the plugin's health at one moment.
type HealthSnapshot struct {
	Readiness Readiness
	// Reasons has one entry per active (code, scope), ordered by code then scope.
	Reasons []HealthReason
}

type healthSlot struct {
	count   uint32
	failing bool
}

// HealthTracker holds the plugin's readiness and active reasons. It is safe
// for concurrent use. The lifecycle HealthCheck RPC reports it; the host turns
// it into the omniview.plugin.health{state} gauge.
type HealthTracker struct {
	mu    sync.Mutex
	ready bool
	slots [healthCodeCount][healthScopeCount]healthSlot
}

//nolint:gochecknoglobals // process-wide health, like the diagnostics registry
var processHealth = &HealthTracker{}

// Health returns the process-wide tracker.
func Health() *HealthTracker { return processHealth }

// NewHealthTracker returns a tracker in the starting state. Use it in tests; a
// plugin uses Health.
func NewHealthTracker() *HealthTracker { return &HealthTracker{} }

// SetReady ends the starting state. Serve calls it once the lifecycle service
// is registered, so a plugin author needs to call it only to report ready
// later than that.
func (h *HealthTracker) SetReady() {
	h.mu.Lock()
	h.ready = true
	h.mu.Unlock()
}

// SetStarting returns the tracker to the starting state, for a plugin that
// reloads its backends.
func (h *HealthTracker) SetStarting() {
	h.mu.Lock()
	h.ready = false
	h.mu.Unlock()
}

// Degrade reports a reason that reduces function. Readiness is DEGRADED until
// Recover clears every reason. A repeat of the same (code, scope) raises its
// count. An invalid code or scope is ignored.
func (h *HealthTracker) Degrade(code HealthCode, scope HealthScope) {
	h.report(code, scope, false)
}

// Fail reports a reason that stops the plugin's main work. Readiness is
// FAILING until Recover clears it.
func (h *HealthTracker) Fail(code HealthCode, scope HealthScope) {
	h.report(code, scope, true)
}

func (h *HealthTracker) report(code HealthCode, scope HealthScope, failing bool) {
	if code >= healthCodeCount || scope >= healthScopeCount {
		return
	}
	h.mu.Lock()
	s := &h.slots[code][scope]
	if s.count < math.MaxUint32 {
		s.count++
	}
	s.failing = s.failing || failing
	h.mu.Unlock()
}

// Recover clears the reason for (code, scope). Readiness returns to READY
// when no reason remains.
func (h *HealthTracker) Recover(code HealthCode, scope HealthScope) {
	if code >= healthCodeCount || scope >= healthScopeCount {
		return
	}
	h.mu.Lock()
	h.slots[code][scope] = healthSlot{}
	h.mu.Unlock()
}

// Snapshot returns the current readiness and reasons.
func (h *HealthTracker) Snapshot() HealthSnapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := HealthSnapshot{Readiness: ReadinessStarting}
	if h.ready {
		out.Readiness = ReadinessReady
	}
	for c := range h.slots {
		for sc := range h.slots[c] {
			s := h.slots[c][sc]
			if s.count == 0 {
				continue
			}
			out.Reasons = append(out.Reasons, HealthReason{
				Code: HealthCode(c), Scope: HealthScope(sc), Count: s.count, Failing: s.failing,
			})
			switch {
			case s.failing:
				out.Readiness = ReadinessFailing
			case out.Readiness != ReadinessFailing:
				out.Readiness = ReadinessDegraded
			}
		}
	}
	return out
}
