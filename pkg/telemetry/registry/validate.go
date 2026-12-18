package registry

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"time"
)

// Severity of a validation issue.
type Severity string

// Severities.
const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
)

// Issue is one validation finding.
type Issue struct {
	Severity Severity
	Path     string // e.g. "spans.resource.list.attributes[2]"
	Message  string
}

func (i Issue) String() string {
	return fmt.Sprintf("%s: %s: %s", i.Severity, i.Path, i.Message)
}

// Issues is a list of validation findings.
type Issues []Issue

// HasErrors reports whether any issue is an error.
func (is Issues) HasErrors() bool {
	for _, i := range is {
		if i.Severity == SeverityError {
			return true
		}
	}
	return false
}

// Errors returns only the error-severity issues.
func (is Issues) Errors() []Issue {
	var out []Issue
	for _, i := range is {
		if i.Severity == SeverityError {
			out = append(out, i)
		}
	}
	return out
}

// Warnings returns only the warning-severity issues.
func (is Issues) Warnings() []Issue {
	var out []Issue
	for _, i := range is {
		if i.Severity == SeverityWarning {
			out = append(out, i)
		}
	}
	return out
}

var (
	// Dotted lower-case names: omniview.op.domain, error.type, resource.list.
	nameRe = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z0-9_]+)*$`)
	// UCUM-ish units: a base unit or {annotation}, optionally "/" a time unit or annotation.
	unitRe = regexp.MustCompile(
		`^(1|%|\{[a-z_]+\}|ns|us|ms|s|min|h|d|By|KiBy|MiBy|GiBy|bit|Hz)(/(ns|us|ms|s|min|h|d|\{[a-z_]+\}))?$`)
	ownerRe   = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)
	enumValRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.+-]*$`)
	// identRE matches an attribute ident override: an exported Go and TypeScript identifier.
	identRE = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`)
)

func knownType(t AttrType) bool {
	switch t {
	case TypeEnum, TypeString, TypeInt, TypeBool, TypeDouble:
		return true
	}
	return false
}

func knownClass(c Class) bool {
	switch c {
	case ClassPublic, ClassTechnical, ClassPseudonymous, ClassLocal:
		return true
	}
	return false
}

func knownInstrument(i string) bool {
	switch i {
	case InstrumentCounter, InstrumentUpDownCounter, InstrumentHistogram, InstrumentGauge:
		return true
	}
	return false
}

func knownLevel(l string) bool {
	switch l {
	case "debug", "info", "warn", "error", "fatal":
		return true
	}
	return false
}

func knownSampling(s string) bool {
	switch s {
	case SamplingHead, SamplingAlwaysKeepErrors, SamplingAlways:
		return true
	}
	return false
}

func knownSource(s string) bool {
	switch s {
	case "host", "plugin", "frontend":
		return true
	}
	return false
}

// validator collects the findings of one Validate call.
type validator struct {
	r  *Registry
	is Issues
}

func (v *validator) errf(path, f string, a ...any) {
	v.is = append(v.is, Issue{Severity: SeverityError, Path: path, Message: fmt.Sprintf(f, a...)})
}

func (v *validator) warnf(path, f string, a ...any) {
	v.is = append(v.is, Issue{Severity: SeverityWarning, Path: path, Message: fmt.Sprintf(f, a...)})
}

// Validate checks the registry and returns every finding. Errors make the
// registry unusable; warnings are reported by codegen and CI.
//
// Rules:
//   - version is 1; names are dotted lower-case; owners are set.
//   - attribute type is enum|string|int|bool|double; enums have unique,
//     non-empty values; non-enums have none; class is
//     public|technical|pseudonymous|local.
//   - expires is "never" or YYYY-MM-DD (required on spans and metrics).
//   - every attribute referenced by a span, metric, event or the resource list
//     is declared, and none is listed twice.
//   - metrics: instrument counter|updown_counter|histogram|gauge, a UCUM-ish
//     unit, buckets only on histograms and strictly ascending, aggregation
//     explicit|exponential (exponential only on histograms, without buckets),
//     and no pseudonymous attributes (contract principle 5). Unbounded string
//     attributes that are not local on a metric are a warning; values_from
//     bounds a string attribute.
//   - attributes: values_from is spans, and only on string attributes.
//   - spans: sampling head|always_keep_errors|always; sources host|plugin|frontend.
//   - events: level debug|info|warn|error|fatal.
//   - forbidden keys are not declared as attributes.
func (r *Registry) Validate() Issues {
	v := &validator{r: r}
	if r.Version != 1 {
		v.errf("version", "unsupported version %d (want 1)", r.Version)
	}
	for _, name := range r.AttributeNames() {
		v.attribute(name, r.Attributes[name])
	}
	for _, name := range r.SpanNames() {
		v.span(name, r.Spans[name])
	}
	for _, name := range r.MetricNames() {
		v.metric(name, r.Metrics[name])
	}
	for _, name := range r.EventNames() {
		v.event(name, r.Events[name])
	}
	v.refs("resource", r.Resource, false)
	v.forbidden()

	is := v.is
	sort.SliceStable(is, func(i, j int) bool {
		if is[i].Severity != is[j].Severity {
			return is[i].Severity == SeverityError
		}
		return is[i].Path < is[j].Path
	})
	return is
}

func (v *validator) expiry(path, exp string, required bool) {
	switch exp {
	case "":
		if required {
			v.errf(path, "expires is required (YYYY-MM-DD or never)")
		}
	case Never:
	default:
		if _, err := time.Parse(time.DateOnly, exp); err != nil {
			v.errf(path, "expires %q is not YYYY-MM-DD or never", exp)
		}
	}
}

func (v *validator) owner(path, owner string) {
	if owner == "" {
		v.errf(path, "owner is required")
	} else if !ownerRe.MatchString(owner) {
		v.errf(path, "owner %q must match %s", owner, ownerRe)
	}
}

func (v *validator) name(path, name string) {
	if !nameRe.MatchString(name) {
		v.errf(path, "name must be dotted lower-case")
	}
}

func (v *validator) refs(path string, refs []string, metric bool) {
	seen := map[string]bool{}
	for i, k := range refs {
		p := fmt.Sprintf("%s[%d]", path, i)
		if seen[k] {
			v.errf(p, "attribute %q listed twice", k)
		}
		seen[k] = true
		a, ok := v.r.Attributes[k]
		if !ok || a == nil {
			v.errf(p, "attribute %q is not declared", k)
			continue
		}
		if !metric {
			continue
		}
		if a.Class == ClassPseudonymous {
			v.errf(p, "metric attribute %q is pseudonymous; metrics never carry install or session IDs", k)
		}
		if a.Type == TypeString && a.Class != ClassLocal && !a.Bounded() {
			v.warnf(p, "metric attribute %q is an unbounded string; prefer an enum or bucket", k)
		}
	}
}

func (v *validator) attribute(name string, a *Attribute) {
	path := "attributes." + name
	if a == nil {
		v.errf(path, "empty declaration")
		return
	}
	v.name(path, name)
	if !knownType(a.Type) {
		v.errf(path, "type %q must be one of enum|string|int|bool|double", a.Type)
	}
	if !knownClass(a.Class) {
		v.errf(path, "class %q must be one of public|technical|pseudonymous|local", a.Class)
	}
	v.owner(path, a.Owner)
	v.expiry(path, a.Expires, false)
	if a.Type == TypeEnum {
		v.enumValues(path, a.Values)
	} else if len(a.Values) > 0 {
		v.errf(path, "values are only allowed on enum attributes")
	}
	switch a.ValuesFrom {
	case "":
	case ValuesFromSpans:
		if a.Type != TypeString {
			v.errf(path, "values_from is only allowed on string attributes")
		}
	default:
		v.errf(path, "values_from %q must be spans", a.ValuesFrom)
	}
	if a.Ident != "" && !identRE.MatchString(a.Ident) {
		v.errf(path, "ident %q must be an exported identifier ([A-Z][A-Za-z0-9]*)", a.Ident)
	}
	if a.MaxLen < 0 {
		v.errf(path, "max_len must be >= 0")
	}
}

func (v *validator) enumValues(path string, values []string) {
	if len(values) == 0 {
		v.errf(path, "enum must declare values")
	}
	seen := map[string]bool{}
	for i, val := range values {
		if !enumValRe.MatchString(val) {
			v.errf(fmt.Sprintf("%s.values[%d]", path, i), "enum value %q must match %s", val, enumValRe)
		}
		if seen[val] {
			v.errf(fmt.Sprintf("%s.values[%d]", path, i), "duplicate enum value %q", val)
		}
		seen[val] = true
	}
}

func (v *validator) span(name string, s *Span) {
	path := "spans." + name
	if s == nil {
		v.errf(path, "empty declaration")
		return
	}
	v.name(path, name)
	v.owner(path, s.Owner)
	v.expiry(path, s.Expires, true)
	if !knownSampling(s.Sampling) {
		v.errf(path, "sampling %q must be head|always_keep_errors|always", s.Sampling)
	}
	for i, src := range s.Sources {
		if !knownSource(src) {
			v.errf(fmt.Sprintf("%s.sources[%d]", path, i), "source %q must be host|plugin|frontend", src)
		}
	}
	v.refs(path+".attributes", s.Attributes, false)
}

func (v *validator) metric(name string, m *Metric) {
	path := "metrics." + name
	if m == nil {
		v.errf(path, "empty declaration")
		return
	}
	v.name(path, name)
	v.owner(path, m.Owner)
	v.expiry(path, m.Expires, true)
	if !knownInstrument(m.Instrument) {
		v.errf(path, "instrument %q must be counter|updown_counter|histogram|gauge", m.Instrument)
	}
	if m.Unit == "" {
		v.errf(path, "unit is required")
	} else if !unitRe.MatchString(m.Unit) {
		v.errf(path, "unit %q is not UCUM-style (ms, s, By, 1, {frame}, By/s, ...)", m.Unit)
	}
	if len(m.Buckets) > 0 && m.Instrument != InstrumentHistogram {
		v.errf(path, "buckets are only allowed on histograms")
	}
	for i, b := range m.Buckets {
		if math.IsNaN(b) || math.IsInf(b, 0) {
			v.errf(fmt.Sprintf("%s.buckets[%d]", path, i), "bucket boundary %v is not a finite number", b)
		}
	}
	for i := 1; i < len(m.Buckets); i++ {
		if !(m.Buckets[i] > m.Buckets[i-1]) { // also rejects NaN
			v.errf(fmt.Sprintf("%s.buckets[%d]", path, i),
				"buckets must be strictly ascending (%v after %v)", m.Buckets[i], m.Buckets[i-1])
		}
	}
	switch m.Aggregation {
	case "", AggregationExplicit:
		if m.Instrument == InstrumentHistogram && len(m.Buckets) == 0 {
			v.warnf(path, "histogram has no explicit buckets; SDK defaults are rarely right "+
				"(list buckets, or set aggregation: exponential)")
		}
	case AggregationExponential:
		if m.Instrument != InstrumentHistogram {
			v.errf(path, "aggregation exponential is only allowed on histograms")
		}
		if len(m.Buckets) > 0 {
			v.errf(path, "an exponential histogram has no buckets")
		}
	default:
		v.errf(path, "aggregation %q must be explicit|exponential", m.Aggregation)
	}
	v.refs(path+".attributes", m.Attributes, true)
}

func (v *validator) event(name string, e *Event) {
	path := "events." + name
	if e == nil {
		v.errf(path, "empty declaration")
		return
	}
	v.name(path, name)
	if !knownLevel(e.Level) {
		v.errf(path, "level %q must be debug|info|warn|error|fatal", e.Level)
	}
	if !knownClass(e.Class) {
		v.errf(path, "class %q must be one of public|technical|pseudonymous|local", e.Class)
	}
	if e.Owner != "" {
		v.owner(path, e.Owner)
	}
	v.expiry(path, e.Expires, false)
	v.refs(path+".attributes", e.Attributes, false)
}

func (v *validator) forbidden() {
	forb := map[string]bool{}
	for i, k := range v.r.Forbidden {
		p := fmt.Sprintf("forbidden[%d]", i)
		if forb[k] {
			v.errf(p, "forbidden key %q listed twice", k)
		}
		forb[k] = true
		if _, ok := v.r.Attributes[k]; ok {
			v.errf(p, "forbidden key %q is also declared as an attribute", k)
		}
	}
}
