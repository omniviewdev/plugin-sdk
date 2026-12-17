// Package registry loads the Omniview telemetry registry (telemetry/registry.yaml) described in
// plans/00-architecture-contract.md section 6 and answers the questions the analyzers ask of it.
package registry

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"

	"gopkg.in/yaml.v3"
)

// DefaultPath is the registry location relative to a repository root.
const DefaultPath = "telemetry/registry.yaml"

// Data classes from the contract (section 5).
const (
	ClassPublic       = "public"
	ClassTechnical    = "technical"
	ClassPseudonymous = "pseudonymous"
	ClassLocal        = "local"
)

// Attribute is one declared attribute key.
type Attribute struct {
	Type    string   `yaml:"type"`
	Values  []string `yaml:"values"`
	Class   string   `yaml:"class"`
	Owner   string   `yaml:"owner"`
	Note    string   `yaml:"note"`
	Expires string   `yaml:"expires"`
}

// Span is one declared span name.
type Span struct {
	Owner      string   `yaml:"owner"`
	Expires    string   `yaml:"expires"`
	Sampling   string   `yaml:"sampling"`
	Attributes []string `yaml:"attributes"`
}

// Metric is one declared metric.
type Metric struct {
	Instrument string    `yaml:"instrument"`
	Unit       string    `yaml:"unit"`
	Buckets    []float64 `yaml:"buckets"`
	Owner      string    `yaml:"owner"`
	Expires    string    `yaml:"expires"`
	Attributes []string  `yaml:"attributes"`
}

// Event is one declared log event.
type Event struct {
	Level      string   `yaml:"level"`
	Class      string   `yaml:"class"`
	Attributes []string `yaml:"attributes"`
}

// Registry is the parsed registry file.
type Registry struct {
	Version    int                  `yaml:"version"`
	Attributes map[string]Attribute `yaml:"attributes"`
	Spans      map[string]Span      `yaml:"spans"`
	Metrics    map[string]Metric    `yaml:"metrics"`
	Events     map[string]Event     `yaml:"events"`

	// Path is where the registry was read from.
	Path string `yaml:"-"`
}

// Parse decodes registry YAML and validates the fields the analyzers depend on.
func Parse(data []byte) (*Registry, error) {
	var r Registry
	if err := yaml.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("parse registry: %w", err)
	}
	if r.Version != 1 {
		return nil, fmt.Errorf("registry version %d unsupported (want 1)", r.Version)
	}
	for k, a := range r.Attributes {
		switch a.Class {
		case ClassPublic, ClassTechnical, ClassPseudonymous, ClassLocal:
		default:
			return nil, fmt.Errorf("attribute %q: unknown class %q", k, a.Class)
		}
	}
	return &r, nil
}

// Load reads and parses a registry file.
func Load(path string) (*Registry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read registry: %w", err)
	}
	r, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	r.Path = path
	return r, nil
}

// ErrNotFound is returned by Source.Find when no registry file exists at any candidate path.
var ErrNotFound = errors.New("telemetry registry not found")

// Source locates registry files and caches what it loaded (or did not find) per path. The zero
// value is ready to use.
type Source struct {
	// Path is the registry path from the -registry flag (DefaultPath when empty).
	Path string

	mu    sync.Mutex
	cache map[string]cached
}

type cached struct {
	reg *Registry
	err error
}

// Shared is the source behind every analyzer's -registry flag, so setting it on one analyzer (for
// example -telemetryattrs.registry=...) configures all of them.
//
//nolint:gochecknoglobals // go/analysis flags are package-level; one flag value serves every analyzer
var Shared = &Source{Path: DefaultPath}

// Find resolves the registry for a package directory. A relative Path is tried against the
// working directory first and then against each parent of pkgDir, so the default
// "telemetry/registry.yaml" finds the registry at the repository root whichever package is being
// analyzed. It returns ErrNotFound when no registry exists, which callers treat as "registry
// checks disabled" (so the linter can be adopted before a registry is written).
func (s *Source) Find(pkgDir string) (*Registry, error) {
	for _, c := range candidates(s.Path, pkgDir) {
		reg, err := s.load(c)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		return reg, err
	}
	return nil, ErrNotFound
}

// load reads one candidate path through the cache.
func (s *Source) load(path string) (*Registry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if hit, ok := s.cache[path]; ok {
		return hit.reg, hit.err
	}
	reg, err := Load(path)
	if s.cache == nil {
		s.cache = map[string]cached{}
	}
	s.cache[path] = cached{reg: reg, err: err}
	return reg, err
}

// candidates lists the paths Find tries, in order.
func candidates(flagPath, pkgDir string) []string {
	if flagPath == "" {
		flagPath = DefaultPath
	}
	if filepath.IsAbs(flagPath) {
		return []string{flagPath}
	}
	var out []string
	if wd, err := os.Getwd(); err == nil {
		out = append(out, filepath.Join(wd, flagPath))
	}
	for dir := pkgDir; dir != "" && dir != "." && dir != string(filepath.Separator); {
		out = append(out, filepath.Join(dir, flagPath))
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return out
}

// Attr returns the declared attribute, if any.
func (r *Registry) Attr(key string) (Attribute, bool) {
	if r == nil {
		return Attribute{}, false
	}
	a, ok := r.Attributes[key]
	return a, ok
}

// IsLocal reports whether key is declared with class: local.
func (r *Registry) IsLocal(key string) bool {
	a, ok := r.Attr(key)
	return ok && a.Class == ClassLocal
}

// Metric returns the declared metric, if any.
func (r *Registry) Metric(name string) (Metric, bool) {
	if r == nil {
		return Metric{}, false
	}
	m, ok := r.Metrics[name]
	return m, ok
}

// sensitiveToken reports whether a key segment usually carries an identifier of the user's
// infrastructure (contract principle 4), and what it carries. "name" alone is included because
// pod.name, resource_name, node name etc. all carry object names.
func sensitiveToken(seg string) (string, bool) {
	switch seg {
	case "namespace":
		return "namespace name", true
	case "context":
		return "kube context name", true
	case "cluster":
		return "cluster name", true
	case "connection":
		return "connection id (embeds kube context name)", true
	case "name":
		return "object or user-chosen name", true
	case "path":
		return "file system or URL path", true
	case "url":
		return "URL", true
	case "uri":
		return "URI", true
	case "host", "hostname":
		return "hostname", true
	case "user", "username":
		return "user name", true
	case "email":
		return "email address", true
	case "selector":
		return "label selector (embeds names)", true
	case "node":
		return "node name", true
	case "repo":
		return "repository name or URL", true
	}
	return "", false
}

// sensitivePair reports whether two adjacent segments ("resource.id") together name an
// identifier, and what it is.
func sensitivePair(pair string) (string, bool) {
	switch pair {
	case "resource.id", "resource.name":
		return "resource (object) name", true
	case "resource.key":
		return "resource key (embeds namespace/name)", true
	case "pod.namespace":
		return "namespace name", true
	}
	return "", false
}

// benignAfter reports whether a segment makes a sensitive token harmless when it follows it, as
// in "user.count" or "namespace_count" (a number, not an identifier).
func benignAfter(seg string) bool {
	switch seg {
	case "count", "class", "kind", "type", "ref", "bucket", "hash", "len", "length", "known",
		"source", "strategy", "size", "total", "scope", "mode", "state", "status", "arch", "os",
		"port", "pinned", "reason", "code":
		return true
	}
	return false
}

// semconvTechnical reports whether key is an OpenTelemetry semantic-convention key whose values
// are bounded or describe the build/runtime rather than the user's infrastructure, even though a
// segment looks sensitive (service.name, service.namespace, host.arch).
func semconvTechnical(key string) bool {
	switch key {
	case "service.name", "service.namespace", "service.version", "service.instance.id",
		"telemetry.sdk.name", "telemetry.sdk.language", "telemetry.sdk.version",
		"process.runtime.name", "process.runtime.version", "os.type", "os.version",
		"host.arch", "rpc.system", "rpc.service", "rpc.method", "http.route",
		"http.request.method", "http.response.status_code", "error.type",
		"exception.type", "deployment.environment.name", "otel.scope.name":
		return true
	}
	return false
}

// Split breaks a key into lower-case segments on '.', '_', '-', '/' and camelCase boundaries
// (connectionID -> connection, id), so log keys written in camelCase are classified too.
func Split(key string) []string {
	var b strings.Builder
	rs := []rune(key)
	for i, r := range rs {
		if i > 0 && unicode.IsUpper(r) && (unicode.IsLower(rs[i-1]) ||
			(i+1 < len(rs) && unicode.IsLower(rs[i+1]) && unicode.IsUpper(rs[i-1]))) {
			b.WriteRune('_')
		}
		b.WriteRune(r)
	}
	return strings.FieldsFunc(strings.ToLower(b.String()), func(r rune) bool {
		return r == '.' || r == '_' || r == '-' || r == '/'
	})
}

// Sensitive reports whether key looks like it carries a raw identifier of the user's
// infrastructure, and why. It is a name heuristic; the registry decides in the end.
func Sensitive(key string) (string, bool) {
	if semconvTechnical(key) {
		return "", false
	}
	segs := Split(key)
	for i := 0; i+1 < len(segs); i++ {
		if why, ok := sensitivePair(segs[i] + "." + segs[i+1]); ok {
			if i+2 < len(segs) && benignAfter(segs[i+2]) {
				continue
			}
			return why, true
		}
	}
	for i, s := range segs {
		why, ok := sensitiveToken(s)
		if !ok {
			continue
		}
		if i+1 < len(segs) && benignAfter(segs[i+1]) {
			continue
		}
		// "connection" is only sensitive as the identifier itself (connection, connection_id,
		// connection.id); connection.state, connection_count etc. are not.
		if s == "connection" && i+1 < len(segs) && segs[i+1] != "id" {
			continue
		}
		return why, true
	}
	return "", false
}

// AllowsSensitive reports whether the registry declaration makes a sensitive-looking key
// acceptable: class local (never uploaded) or a closed enum (values validated at export).
func (r *Registry) AllowsSensitive(key string) bool {
	a, ok := r.Attr(key)
	if !ok {
		return false
	}
	return a.Class == ClassLocal || (a.Type == "enum" && len(a.Values) > 0) || a.Class == ClassPseudonymous
}
