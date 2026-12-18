// Package registry loads and validates Omniview's telemetry registry
// (telemetry/registry.yaml, contract section 6) and turns it into a runtime
// Policy that exporters, the hub and the relay allow-list share.
//
// Every span name, metric, log event and attribute key that Omniview emits is
// declared once in the registry with a data class, an owner and an expiry.
// Anything not declared is dropped at export. The same file feeds codegen
// (Go and TypeScript constants, the Alloy allow-list, the frontend JSON schema
// and the catalogue), so the client and the relay cannot drift apart.
//
// Format summary (see registry.yaml at the module root for a full example):
//
//	version: 1
//	resource: [service.name, ...]          # keys allowed on the OTel resource
//	forbidden: [host.name, ...]            # keys that must never leave the machine
//	attributes:
//	  omniview.outcome: {type: enum, values: [...], class: technical, owner: core}
//	spans:
//	  resource.list: {owner: core, expires: never, sampling: head, attributes: [...]}
//	metrics:
//	  omniview.binding.duration: {instrument: histogram, unit: ms, buckets: [...], ...}
//	events:
//	  plugin.crash: {level: error, class: technical, attributes: [...]}
//
// The resource and forbidden lists are an extension of the contract draft:
// they make resource filtering registry-driven as well.
package registry

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"time"

	"gopkg.in/yaml.v3"
)

// AttrType is the declared value type of an attribute.
type AttrType string

// Attribute types.
const (
	TypeEnum   AttrType = "enum"
	TypeString AttrType = "string"
	TypeInt    AttrType = "int"
	TypeBool   AttrType = "bool"
	TypeDouble AttrType = "double"
)

// Class is the data class of an attribute (contract section 5).
type Class string

// Data classes.
const (
	// ClassPublic is build, OS and version information.
	ClassPublic Class = "public"
	// ClassTechnical is enums, durations, counts, buckets and error classes.
	ClassTechnical Class = "technical"
	// ClassPseudonymous is install and session IDs, uploaded only per contract section 3.
	ClassPseudonymous Class = "pseudonymous"
	// ClassLocal never leaves the machine: raw names, refs, messages, paths.
	ClassLocal Class = "local"
)

// Signal names a kind of telemetry item in the registry.
type Signal string

// Signals.
const (
	SignalSpan     Signal = "span"
	SignalMetric   Signal = "metric"
	SignalEvent    Signal = "event"
	SignalResource Signal = "resource"
)

// Sampling modes for spans.
const (
	SamplingHead             = "head"
	SamplingAlwaysKeepErrors = "always_keep_errors"
	SamplingAlways           = "always"
)

// Metric instruments.
const (
	InstrumentCounter       = "counter"
	InstrumentUpDownCounter = "updown_counter"
	InstrumentHistogram     = "histogram"
	InstrumentGauge         = "gauge"
)

// Histogram aggregations. A histogram is explicit (bucket boundaries listed
// in the registry) unless it declares aggregation: exponential, which has no
// boundaries: the SDK picks the scale (contract v2, latency histograms).
const (
	AggregationExplicit    = "explicit"
	AggregationExponential = "exponential"
)

// Attribute value sources. An attribute with values_from: spans is a string
// whose values are the declared span names, so it is bounded by the registry.
const ValuesFromSpans = "spans"

// Expiry value meaning "does not expire".
const Never = "never"

// Registry is the parsed registry file.
type Registry struct {
	Version    int                   `yaml:"version"`
	Resource   []string              `yaml:"resource"`
	Forbidden  []string              `yaml:"forbidden"`
	Attributes map[string]*Attribute `yaml:"attributes"`
	Spans      map[string]*Span      `yaml:"spans"`
	Metrics    map[string]*Metric    `yaml:"metrics"`
	Events     map[string]*Event     `yaml:"events"`
}

// Attribute declares one attribute key.
type Attribute struct {
	Type    AttrType `yaml:"type"`
	Values  []string `yaml:"values,omitempty"`
	Class   Class    `yaml:"class"`
	Owner   string   `yaml:"owner"`
	Expires string   `yaml:"expires,omitempty"`
	Note    string   `yaml:"note,omitempty"`
	// MaxLen bounds string values (after scrubbing). Zero means the policy default.
	MaxLen int `yaml:"max_len,omitempty"`
	// Ident overrides the identifier that code generators derive from the key
	// (for example "ErrorClassLegacy" for error_class next to error.class).
	// Empty means derive it from the key.
	Ident string `yaml:"ident,omitempty"`
	// ValuesFrom bounds a string attribute by a list the registry already
	// declares: "spans" means each value is a declared span name. Empty
	// means the attribute is free text.
	ValuesFrom string `yaml:"values_from,omitempty"`
}

// Bounded reports whether the attribute can only take a known, finite set of
// values: an enum, or a string whose values come from the registry.
func (a *Attribute) Bounded() bool {
	return a.Type == TypeEnum || a.ValuesFrom != ""
}

// AllowsValue reports whether v is a declared value of an enum attribute.
// Non-enum attributes accept any value.
func (a *Attribute) AllowsValue(v string) bool {
	if a.Type != TypeEnum {
		return true
	}
	for _, x := range a.Values {
		if x == v {
			return true
		}
	}
	return false
}

// Span declares one span name.
type Span struct {
	Owner      string   `yaml:"owner"`
	Expires    string   `yaml:"expires"`
	Sampling   string   `yaml:"sampling,omitempty"`
	Sources    []string `yaml:"sources,omitempty"` // host | plugin | frontend; empty = any
	Attributes []string `yaml:"attributes"`
	Note       string   `yaml:"note,omitempty"`
}

// Metric declares one metric instrument.
type Metric struct {
	Instrument string    `yaml:"instrument"`
	Unit       string    `yaml:"unit"`
	Buckets    []float64 `yaml:"buckets,omitempty"`
	// Aggregation is explicit (the default) or exponential; only histograms
	// may set it, and an exponential histogram has no buckets.
	Aggregation string   `yaml:"aggregation,omitempty"`
	Owner       string   `yaml:"owner"`
	Expires     string   `yaml:"expires"`
	Attributes  []string `yaml:"attributes"`
	Note        string   `yaml:"note,omitempty"`
}

// Exponential reports whether the metric is an exponential histogram.
func (m *Metric) Exponential() bool {
	return m.Instrument == InstrumentHistogram && m.Aggregation == AggregationExponential
}

// Event declares one named log event. The log body is local-only.
type Event struct {
	Level      string   `yaml:"level"`
	Class      Class    `yaml:"class"`
	Owner      string   `yaml:"owner,omitempty"`
	Expires    string   `yaml:"expires,omitempty"`
	Attributes []string `yaml:"attributes"`
	Note       string   `yaml:"note,omitempty"`
}

// LoadFile reads, parses and validates a registry file. Validation errors are
// returned as a *ValidationError; warnings are available from Validate.
func LoadFile(path string) (*Registry, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

// Parse parses and validates registry YAML. Unknown fields are rejected.
func Parse(b []byte) (*Registry, error) {
	r, err := Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	if issues := r.Validate(); issues.HasErrors() {
		return nil, &ValidationError{Issues: issues.Errors()}
	}
	return r, nil
}

// Decode parses registry YAML without validating it.
func Decode(rd io.Reader) (*Registry, error) {
	dec := yaml.NewDecoder(rd)
	dec.KnownFields(true)
	var r Registry
	if err := dec.Decode(&r); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("registry: empty document")
		}
		return nil, fmt.Errorf("registry: %w", err)
	}
	if r.Attributes == nil {
		r.Attributes = map[string]*Attribute{}
	}
	if r.Spans == nil {
		r.Spans = map[string]*Span{}
	}
	if r.Metrics == nil {
		r.Metrics = map[string]*Metric{}
	}
	if r.Events == nil {
		r.Events = map[string]*Event{}
	}
	for _, s := range r.Spans {
		if s != nil && s.Sampling == "" {
			s.Sampling = SamplingHead
		}
	}
	return &r, nil
}

// ValidationError lists the error-severity issues found in a registry.
type ValidationError struct {
	Issues []Issue
}

func (e *ValidationError) Error() string {
	var b bytes.Buffer
	fmt.Fprintf(&b, "registry: %d validation error(s)", len(e.Issues))
	for _, is := range e.Issues {
		b.WriteString("\n  ")
		b.WriteString(is.String())
	}
	return b.String()
}

// ExpiredEntry is a registry entry whose expiry date has passed.
type ExpiredEntry struct {
	Signal  Signal // span, metric, event, or "" for an attribute
	Kind    string // "attribute", "span", "metric", "event"
	Name    string
	Owner   string
	Expires time.Time
}

func (e ExpiredEntry) String() string {
	return fmt.Sprintf("%s %s (owner %s) expired %s", e.Kind, e.Name, e.Owner, e.Expires.Format(time.DateOnly))
}

// Expired returns every entry whose expiry date is on or before now, sorted by
// kind and name. Entries with expires: never (or no expiry) are skipped.
func (r *Registry) Expired(now time.Time) []ExpiredEntry {
	var out []ExpiredEntry
	add := func(kind string, sig Signal, name, owner, exp string) {
		if exp == "" || exp == Never {
			return
		}
		t, err := time.Parse(time.DateOnly, exp)
		if err != nil {
			return
		}
		if !now.Before(t) {
			out = append(out, ExpiredEntry{Signal: sig, Kind: kind, Name: name, Owner: owner, Expires: t})
		}
	}
	for n, a := range r.Attributes {
		add("attribute", "", n, a.Owner, a.Expires)
	}
	for n, s := range r.Spans {
		add("span", SignalSpan, n, s.Owner, s.Expires)
	}
	for n, m := range r.Metrics {
		add("metric", SignalMetric, n, m.Owner, m.Expires)
	}
	for n, e := range r.Events {
		add("event", SignalEvent, n, e.Owner, e.Expires)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// Sorted helpers used by codegen and the catalogue.

// AttributeNames returns attribute keys in sorted order.
func (r *Registry) AttributeNames() []string { return sortedKeys(r.Attributes) }

// SpanNames returns span names in sorted order.
func (r *Registry) SpanNames() []string { return sortedKeys(r.Spans) }

// MetricNames returns metric names in sorted order.
func (r *Registry) MetricNames() []string { return sortedKeys(r.Metrics) }

// EventNames returns event names in sorted order.
func (r *Registry) EventNames() []string { return sortedKeys(r.Events) }

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
