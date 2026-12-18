package privacy

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/instrumentation"
	sdkresource "go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/registry"
)

// Destination says what an exporter feeds.
type Destination int

const (
	// DestUpload feeds the spool and the network. Local-class attributes are
	// stripped, technical strings scrubbed, and the consent level gates spans.
	DestUpload Destination = iota
	// DestLocal feeds the local store. Local-class attributes are kept and
	// nothing is scrubbed, but undeclared names and keys are still dropped and
	// forbidden keys removed, so the local store obeys the same schema.
	DestLocal
	// DestBundle feeds a problem report the person previews before sending.
	// No consent level gates it (sending is their explicit choice). Local-class
	// attributes are dropped except refs (keys ending in ".ref", see IsRefKey),
	// and technical strings are scrubbed with the exporter's Scrubber: give it
	// WithLocalIdentity and the plugins' literals.
	DestBundle
)

const (
	// DefaultMaxValueLen is the default ExporterOptions.MaxValueLen.
	DefaultMaxValueLen = 256
	// statusDescMaxLen caps a scrubbed span status description.
	statusDescMaxLen = 256
	// resCacheMax bounds the filtered-resource cache; providers are few.
	resCacheMax = 64
)

// Drop reasons (registry enum omniview.telemetry.drop_reason).
const (
	DropUndeclaredSpan      = "undeclared_span"
	DropUndeclaredAttribute = "undeclared_attribute"
	DropLocalAttribute      = "local_attribute"
	DropForbiddenAttribute  = "forbidden_attribute"
	DropInvalidValue        = "invalid_value"
	DropConsent             = "consent"
	// DropUndeclaredMetric counts metrics whose name the registry does not declare.
	DropUndeclaredMetric = "undeclared_metric"
	// DropUndeclaredEvent counts log records that are not a declared event, on upload.
	DropUndeclaredEvent = "undeclared_event"
	// DropPseudonymousAttribute counts install and session ids removed from
	// metrics and logs on upload; only traces may carry them (contract section 3).
	DropPseudonymousAttribute = "pseudonymous_attribute"
	// DropUnfilteredResource counts log records whose resource carries keys the
	// policy removes. A log record's resource cannot be rewritten, so build the
	// logger provider with the exporter's FilterResource.
	DropUnfilteredResource = "unfiltered_resource"
	// DropUnfilteredScope counts log records whose instrumentation scope
	// carries attributes, on upload and bundle; a log record's scope cannot be
	// rewritten.
	DropUnfilteredScope = "unfiltered_scope"
)

// ExporterOptions configures a PolicyExporter.
type ExporterOptions struct {
	// Policy is required.
	Policy *registry.Policy
	// Level is the initial consent level (DefaultLevel when empty).
	Level Level
	// Destination selects upload or local-store behaviour.
	Destination Destination
	// Scrubber scrubs technical string values and exception messages on
	// upload. Defaults to NewScrubber().
	Scrubber *Scrubber
	// SlowThreshold marks a span slow; at level "error" only traces with an
	// error or a slow span are uploaded. Default 1s.
	SlowThreshold time.Duration
	// MaxValueLen caps string values when the attribute declares no max_len.
	// Default 256.
	MaxValueLen int
	// OnDrop, if set, is called with a drop reason and count (feed the
	// omniview.telemetry.dropped counter from it). It must not block.
	OnDrop func(reason string, n int)
}

// Stats counts what the exporter did. All fields are cumulative. Each
// exporter fills the fields of its own signal and the shared attribute ones.
type Stats struct {
	SpansIn, SpansOut                           int64
	SpansUndeclared, SpansConsent, SpansSampled int64
	MetricsIn, MetricsOut                       int64
	MetricsUndeclared, MetricsConsent           int64
	MetricsInvalid                              int64
	RecordsIn, RecordsOut                       int64
	RecordsUndeclared, RecordsConsent           int64
	RecordsUnfiltered                           int64
	AttrsUndeclared, AttrsLocal, AttrsForbidden int64
	AttrsInvalid, AttrsPseudonymous             int64
	ValuesScrubbed                              int64
}

// PolicyExporter wraps an sdktrace.SpanExporter and enforces the registry and
// the consent level on every span before it reaches the wrapped exporter:
//
//   - spans whose name is not declared are dropped;
//   - attributes not declared for that span name are dropped, as are
//     forbidden keys and (on upload) local-class keys;
//   - values must match the declared type (and enum values); others are dropped;
//   - on upload, technical-class strings, exception messages and the status
//     description are scrubbed and truncated;
//   - span events other than "exception" and declared events are dropped,
//     link attributes are dropped;
//   - resource keys not in the registry's resource list, or forbidden
//     (host.name, host.id, process.command_args, ...), are dropped;
//   - on upload, levels off/local/crash export nothing, error exports only
//     traces (within the batch) containing an error or slow span, all exports
//     everything that the sampler kept.
//
// Use it as the exporter of a BatchSpanProcessor. It is safe for concurrent use
// and the level can be changed live with SetLevel.
type PolicyExporter struct {
	policyCore
	next sdktrace.SpanExporter
	slow time.Duration
}

var _ sdktrace.SpanExporter = (*PolicyExporter)(nil)

// NewPolicyExporter wraps next.
func NewPolicyExporter(next sdktrace.SpanExporter, opts ExporterOptions) *PolicyExporter {
	e := &PolicyExporter{next: next, slow: opts.SlowThreshold}
	e.init(opts)
	if e.slow <= 0 {
		e.slow = time.Second
	}
	return e
}

// ExportSpans filters spans and forwards the survivors.
func (e *PolicyExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	e.spansIn.Add(int64(len(spans)))
	level := e.Level()
	if e.dest != DestBundle && (level == LevelOff || (e.dest == DestUpload && !level.AtLeast(LevelError))) {
		e.drop(DropConsent, &e.spansConsent, len(spans))
		return nil
	}

	kept := e.keepDeclared(spans)
	if e.dest == DestUpload && level == LevelError {
		kept = e.keepInteresting(kept)
	}

	out := make([]sdktrace.ReadOnlySpan, 0, len(kept))
	for _, s := range kept {
		out = append(out, e.filterSpan(s))
	}
	if len(out) == 0 {
		return nil
	}
	e.spansOut.Add(int64(len(out)))
	return e.next.ExportSpans(ctx, out)
}

// keepDeclared returns the spans whose names the registry declares.
func (e *PolicyExporter) keepDeclared(spans []sdktrace.ReadOnlySpan) []sdktrace.ReadOnlySpan {
	kept := make([]sdktrace.ReadOnlySpan, 0, len(spans))
	for _, s := range spans {
		if !e.pol.Declared(registry.SignalSpan, s.Name()) {
			e.drop(DropUndeclaredSpan, &e.spansUndeclared, 1)
			continue
		}
		kept = append(kept, s)
	}
	return kept
}

// keepInteresting implements level "error": it keeps only the traces that have
// an error or slow span in this batch. It filters kept in place.
func (e *PolicyExporter) keepInteresting(kept []sdktrace.ReadOnlySpan) []sdktrace.ReadOnlySpan {
	interesting := map[trace.TraceID]bool{}
	for _, s := range kept {
		if s.Status().Code == codes.Error || s.EndTime().Sub(s.StartTime()) >= e.slow {
			interesting[s.SpanContext().TraceID()] = true
		}
	}
	n := 0
	for _, s := range kept {
		if interesting[s.SpanContext().TraceID()] {
			kept[n] = s
			n++
		}
	}
	e.drop(DropConsent, &e.spansSampled, len(kept)-n)
	return kept[:n]
}

// Shutdown shuts down the wrapped exporter.
func (e *PolicyExporter) Shutdown(ctx context.Context) error { return e.next.Shutdown(ctx) }

func (e *PolicyExporter) filterSpan(s sdktrace.ReadOnlySpan) sdktrace.ReadOnlySpan {
	name := s.Name()
	attrs := e.filterAttrs(registry.SignalSpan, name, s.Attributes())

	var events []sdktrace.Event
	for _, ev := range s.Events() {
		switch {
		case ev.Name == "exception":
			ev.Attributes = e.filterException(ev.Attributes)
		case e.pol.Declared(registry.SignalEvent, ev.Name):
			ev.Attributes = e.filterAttrs(registry.SignalEvent, ev.Name, ev.Attributes)
		default:
			continue
		}
		ev.DroppedAttributeCount = 0
		events = append(events, ev)
	}

	var links []sdktrace.Link
	for _, l := range s.Links() {
		links = append(links, sdktrace.Link{SpanContext: l.SpanContext})
	}

	st := s.Status()
	if st.Description != "" && e.leaves() {
		st.Description = e.scrubValue(st.Description, statusDescMaxLen)
	}

	return &filteredSpan{
		ReadOnlySpan: s,
		attrs:        attrs,
		events:       events,
		links:        links,
		res:          e.filterResource(s.Resource()),
		status:       st,
		scope:        e.filterScope(s.InstrumentationScope()),
	}
}

// filterScope drops the instrumentation scope's attributes: the registry
// declares none for scopes, and a tracer can carry anything there
// (trace.WithInstrumentationAttributes). Name, version and schema URL stay.
func (e *policyCore) filterScope(sc instrumentation.Scope) instrumentation.Scope {
	if n := sc.Attributes.Len(); n > 0 {
		e.drop(DropUndeclaredAttribute, &e.attrsUndeclared, n)
		sc.Attributes = attribute.NewSet()
	}
	return sc
}

// filterException keeps the OTel exception attributes, each subject to the
// registry like any other attribute (declared, not forbidden, class and type).
func (e *policyCore) filterException(in []attribute.KeyValue) []attribute.KeyValue {
	out := make([]attribute.KeyValue, 0, len(in))
	for _, kv := range in {
		k := string(kv.Key)
		switch k {
		case "exception.type", "exception.message", "exception.stacktrace", "exception.escaped":
		default:
			e.drop(DropUndeclaredAttribute, &e.attrsUndeclared, 1)
			continue
		}
		if e.pol.Forbidden(k) {
			e.drop(DropForbiddenAttribute, &e.attrsForbidden, 1)
			continue
		}
		if v, ok := e.checkValue(k, kv); ok {
			out = append(out, v)
		}
	}
	return out
}

// filterAttrs enforces declaration, class and type for one span or event.
func (e *policyCore) filterAttrs(sig registry.Signal, name string, in []attribute.KeyValue) []attribute.KeyValue {
	out := make([]attribute.KeyValue, 0, len(in))
	for _, kv := range in {
		k := string(kv.Key)
		if e.pol.Forbidden(k) {
			e.drop(DropForbiddenAttribute, &e.attrsForbidden, 1)
			continue
		}
		if !e.pol.Allowed(sig, name, k) {
			e.drop(DropUndeclaredAttribute, &e.attrsUndeclared, 1)
			continue
		}
		if v, ok := e.checkValue(k, kv); ok {
			out = append(out, v)
		}
	}
	return out
}

// checkValue applies class, type and enum checks plus scrubbing to one value.
// A value it rewrites keeps its key k, which the registry declares (checked
// first); telemetrylint's variable-key findings here are baselined for that
// reason.
func (e *policyCore) checkValue(k string, kv attribute.KeyValue) (attribute.KeyValue, bool) {
	a, ok := e.pol.Attribute(k)
	if !ok {
		e.drop(DropUndeclaredAttribute, &e.attrsUndeclared, 1)
		return kv, false
	}
	switch {
	case a.Class == registry.ClassLocal && e.dest == DestUpload,
		a.Class == registry.ClassLocal && e.dest == DestBundle && !IsRefKey(k):
		e.drop(DropLocalAttribute, &e.attrsLocal, 1)
		return kv, false
	case a.Class == registry.ClassPseudonymous && e.noPseudonymous:
		e.drop(DropPseudonymousAttribute, &e.attrsPseudonymous, 1)
		return kv, false
	}
	t := kv.Value.Type()
	invalid := func() (attribute.KeyValue, bool) {
		e.drop(DropInvalidValue, &e.attrsInvalid, 1)
		return kv, false
	}
	switch a.Type {
	case registry.TypeEnum:
		if t != attribute.STRING || !a.AllowsValue(kv.Value.AsString()) {
			return invalid()
		}
		return kv, true
	case registry.TypeBool:
		if t != attribute.BOOL {
			return invalid()
		}
		return kv, true
	case registry.TypeInt:
		if t != attribute.INT64 {
			return invalid()
		}
		return kv, true
	case registry.TypeDouble:
		if t == attribute.FLOAT64 {
			return kv, true
		}
		if t == attribute.INT64 {
			return attribute.Float64(k, float64(kv.Value.AsInt64())), true
		}
		return invalid()
	case registry.TypeString:
		if t != attribute.STRING || !e.pol.FromDeclared(a, kv.Value.AsString()) {
			return invalid()
		}
		v := e.stringValue(a, kv.Value.AsString())
		// Truncation or scrubbing can turn a declared span name into one that is not.
		if !e.pol.FromDeclared(a, v) {
			return invalid()
		}
		return attribute.String(k, v), true
	}
	return invalid()
}

// stringValue truncates a string attribute and, for technical values bound for
// upload, scrubs it.
func (e *policyCore) stringValue(a *registry.Attribute, v string) string {
	maxLen := a.MaxLen
	if maxLen <= 0 {
		maxLen = e.maxLen
	}
	switch {
	case e.leaves() && a.Class == registry.ClassTechnical:
		return e.scrubValue(v, maxLen)
	case e.leaves():
		return truncateRunes(v, maxLen)
	default:
		return v
	}
}

func (e *policyCore) scrubValue(v string, maxLen int) string {
	s := e.scrub.Scrub(v)
	if s != v {
		e.valuesScrubbed.Add(1)
	}
	return truncateRunes(s, maxLen)
}

// filterResource keeps declared, non-forbidden resource keys (uploadable ones
// on upload). Results are cached per resource pointer: the SDK shares one
// resource per provider.
func (e *policyCore) filterResource(r *sdkresource.Resource) *sdkresource.Resource {
	if r == nil {
		return nil
	}
	e.resMu.Lock()
	defer e.resMu.Unlock()
	if f, ok := e.resCache[r]; ok {
		return f
	}
	var kept []attribute.KeyValue
	for _, kv := range r.Attributes() {
		k := string(kv.Key)
		if e.pol.Forbidden(k) {
			e.drop(DropForbiddenAttribute, &e.attrsForbidden, 1)
			continue
		}
		if !e.pol.Allowed(registry.SignalResource, "", k) {
			e.drop(DropUndeclaredAttribute, &e.attrsUndeclared, 1)
			continue
		}
		if v, ok := e.checkValue(k, kv); ok {
			kept = append(kept, v)
		}
	}
	f := sdkresource.NewWithAttributes(r.SchemaURL(), kept...)
	if len(e.resCache) > resCacheMax {
		clear(e.resCache)
	}
	e.resCache[r] = f
	return f
}

// filteredSpan overrides the parts of a ReadOnlySpan the policy changed. The
// embedded interface supplies everything else (and the SDK's private marker).
type filteredSpan struct {
	sdktrace.ReadOnlySpan
	attrs  []attribute.KeyValue
	events []sdktrace.Event
	links  []sdktrace.Link
	res    *sdkresource.Resource
	status sdktrace.Status
	scope  instrumentation.Scope
}

func (s *filteredSpan) Attributes() []attribute.KeyValue { return s.attrs }
func (s *filteredSpan) Events() []sdktrace.Event         { return s.events }
func (s *filteredSpan) Links() []sdktrace.Link           { return s.links }
func (s *filteredSpan) Resource() *sdkresource.Resource  { return s.res }
func (s *filteredSpan) Status() sdktrace.Status          { return s.status }
func (s *filteredSpan) DroppedAttributes() int           { return 0 }
func (s *filteredSpan) DroppedEvents() int               { return 0 }
func (s *filteredSpan) DroppedLinks() int                { return 0 }

// InstrumentationScope returns the scope without its attributes.
func (s *filteredSpan) InstrumentationScope() instrumentation.Scope { return s.scope }

// InstrumentationLibrary is the deprecated name of InstrumentationScope; it is
// overridden too so no exporter reads the unfiltered scope through it.
func (s *filteredSpan) InstrumentationLibrary() instrumentation.Library { //nolint:staticcheck // see above.
	return s.scope
}
