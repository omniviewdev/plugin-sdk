package privacy

import (
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strings"
)

// Level is the effective telemetry consent level (contract section 2).
type Level string

// Consent levels, weakest to strongest.
const (
	LevelOff   Level = "off"
	LevelLocal Level = "local" // default: record locally, upload nothing
	LevelCrash Level = "crash"
	LevelError Level = "error"
	LevelAll   Level = "all"
)

// DefaultLevel is the level of a fresh install.
const DefaultLevel = LevelLocal

// Level ranks, from off to all.
const (
	rankOff = iota
	rankLocal
	rankCrash
	rankError
	rankAll
)

// rank orders the levels from off to all; ok is false for unknown levels,
// which rank like off.
func (l Level) rank() (int, bool) {
	switch l {
	case LevelOff:
		return rankOff, true
	case LevelLocal:
		return rankLocal, true
	case LevelCrash:
		return rankCrash, true
	case LevelError:
		return rankError, true
	case LevelAll:
		return rankAll, true
	}
	return rankOff, false
}

// ParseLevel parses a level name (case-insensitive).
func ParseLevel(s string) (Level, error) {
	l := Level(strings.ToLower(strings.TrimSpace(s)))
	if !l.Valid() {
		return "", fmt.Errorf("privacy: unknown telemetry level %q", s)
	}
	return l, nil
}

// AtLeast reports whether l is at least as permissive as other.
func (l Level) AtLeast(other Level) bool {
	a, _ := l.rank()
	b, _ := other.rank()
	return a >= b
}

// Valid reports whether l is a known level.
func (l Level) Valid() bool {
	_, ok := l.rank()
	return ok
}

// MachinePolicy is the administrator policy file (contract section 2).
type MachinePolicy struct {
	// TelemetryLevel is the maximum level users may choose.
	TelemetryLevel Level `json:"telemetryLevel"`
	// Endpoint overrides the upload endpoint (self-hosted gateway).
	Endpoint string `json:"endpoint,omitempty"`
}

// MachinePolicyPath returns the platform's policy file location.
func MachinePolicyPath() string {
	switch runtime.GOOS {
	case "windows":
		pd := os.Getenv("ProgramData")
		if pd == "" {
			pd = `C:\ProgramData`
		}
		return pd + `\Omniview\policy.json`
	case "darwin":
		return "/Library/Application Support/Omniview/policy.json"
	default:
		return "/etc/omniview/policy.json"
	}
}

// LoadMachinePolicy reads a policy file. A missing file returns (nil, nil):
// no policy is the normal case, not an error.
func LoadMachinePolicy(path string) (*MachinePolicy, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil //nolint:nilnil // no policy file means no policy; callers treat nil as "no cap".
		}
		return nil, err
	}
	var p MachinePolicy
	if err = json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("privacy: policy %s: %w", path, err)
	}
	if p.TelemetryLevel != "" && !p.TelemetryLevel.Valid() {
		return nil, fmt.Errorf("privacy: policy %s: unknown telemetryLevel %q", path, p.TelemetryLevel)
	}
	return &p, nil
}

// ResolveLevel applies the contract's override order, strongest first:
// OMNIVIEW_TELEMETRY=off or DO_NOT_TRACK=1 force off; the machine policy caps
// the level; then the user's setting (DefaultLevel when empty or invalid).
// getenv is usually os.Getenv.
func ResolveLevel(user Level, policy *MachinePolicy, getenv func(string) string) Level {
	if getenv != nil {
		if strings.EqualFold(strings.TrimSpace(getenv("OMNIVIEW_TELEMETRY")), "off") {
			return LevelOff
		}
		if v := strings.TrimSpace(getenv("DO_NOT_TRACK")); v != "" && v != "0" && !strings.EqualFold(v, "false") {
			return LevelOff
		}
	}
	l := user
	if !l.Valid() {
		l = DefaultLevel
	}
	if policy != nil && policy.TelemetryLevel.Valid() && !policy.TelemetryLevel.AtLeast(l) {
		l = policy.TelemetryLevel
	}
	return l
}
