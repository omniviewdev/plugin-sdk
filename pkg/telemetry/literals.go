package telemetry

import (
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	// MaxSensitiveLiterals bounds the literals a process keeps.
	MaxSensitiveLiterals = 512
	// MaxSensitiveLiteralBytes bounds the length of one literal.
	MaxSensitiveLiteralBytes = 256
)

// LiteralKind says what a sensitive literal names.
type LiteralKind int

// Literal kinds. The host uses them only to group literals; every kind is redacted.
const (
	LiteralOther LiteralKind = iota
	LiteralContext
	LiteralServer
	LiteralNamespace
)

// SensitiveLiteral is a value a plugin has seen and that must not leave the
// machine in a crash or issue report.
type SensitiveLiteral struct {
	Kind  LiteralKind
	Value string
}

// LiteralSet is a bounded, deduplicated set of sensitive literals. The package
// functions use a process-wide set; tests may build their own.
type LiteralSet struct {
	mu        sync.Mutex
	seen      map[SensitiveLiteral]struct{}
	list      []SensitiveLiteral
	truncated bool
}

//nolint:gochecknoglobals // process-wide session registry
var defaultLiterals = NewLiteralSet()

// AddSensitiveLiteral records a literal seen this session, for example a
// kubeconfig context name, an API server host or a namespace. The host pulls
// the list to redact those values from reports. The list is bounded: empty
// values, values over MaxSensitiveLiteralBytes, duplicates and entries past
// MaxSensitiveLiterals are dropped. The SDK never logs a value.
func AddSensitiveLiteral(kind LiteralKind, value string) {
	defaultLiterals.Add(kind, value)
}

// SensitiveLiterals returns a copy of the recorded literals and whether any
// were dropped because of the bounds.
func SensitiveLiterals() ([]SensitiveLiteral, bool) {
	return defaultLiterals.Snapshot()
}

// NewLiteralSet returns an empty set.
func NewLiteralSet() *LiteralSet { return &LiteralSet{seen: map[SensitiveLiteral]struct{}{}} }

// Add records a literal under the same rules as AddSensitiveLiteral.
func (s *LiteralSet) Add(kind LiteralKind, value string) {
	value = strings.TrimSpace(value)
	if value == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(value) > MaxSensitiveLiteralBytes || !utf8.ValidString(value) {
		s.truncated = true
		return
	}
	lit := SensitiveLiteral{Kind: kind, Value: value}
	if _, ok := s.seen[lit]; ok {
		return
	}
	if len(s.list) >= MaxSensitiveLiterals {
		s.truncated = true
		return
	}
	s.seen[lit] = struct{}{}
	s.list = append(s.list, lit)
}

// Snapshot returns a copy of the literals and whether any were dropped.
func (s *LiteralSet) Snapshot() ([]SensitiveLiteral, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]SensitiveLiteral(nil), s.list...), s.truncated
}
