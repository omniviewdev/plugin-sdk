package privacy

import (
	"strings"
	"sync"
	"sync/atomic"

	sdkresource "go.opentelemetry.io/otel/sdk/resource"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/registry"
)

// policyCore is the registry and consent state the span, metric and log
// exporters share: attribute checks, scrubbing, resource filtering, the live
// level and the counters.
type policyCore struct {
	pol    *registry.Policy
	dest   Destination
	scrub  *Scrubber
	maxLen int
	onDrop func(string, int)
	level  atomic.Value // Level
	// noPseudonymous drops pseudonymous-class keys too (metrics and logs on upload).
	noPseudonymous bool

	resMu    sync.Mutex
	resCache map[*sdkresource.Resource]*sdkresource.Resource

	spansIn, spansOut, spansUndeclared, spansConsent, spansSampled atomic.Int64
	metricsIn, metricsOut, metricsUndeclared, metricsConsent       atomic.Int64
	metricsInvalid                                                 atomic.Int64
	recordsIn, recordsOut, recordsUndeclared, recordsConsent       atomic.Int64
	recordsUnfiltered                                              atomic.Int64
	attrsUndeclared, attrsLocal, attrsForbidden, attrsInvalid      atomic.Int64
	attrsPseudonymous, valuesScrubbed                              atomic.Int64
}

func (e *policyCore) init(opts ExporterOptions) {
	if opts.Policy == nil {
		panic("privacy: ExporterOptions.Policy is required")
	}
	e.pol = opts.Policy
	e.dest = opts.Destination
	e.scrub = opts.Scrubber
	e.maxLen = opts.MaxValueLen
	e.onDrop = opts.OnDrop
	e.resCache = map[*sdkresource.Resource]*sdkresource.Resource{}
	if e.scrub == nil {
		e.scrub = NewScrubber()
	}
	if e.maxLen <= 0 {
		e.maxLen = DefaultMaxValueLen
	}
	l := opts.Level
	if !l.Valid() {
		l = DefaultLevel
	}
	e.level.Store(l)
}

// leaves reports whether the destination's data leaves the local store, so
// strings are scrubbed and truncated.
func (e *policyCore) leaves() bool { return e.dest != DestLocal }

// IsRefKey reports whether key names a ref: a local-only HMAC of an identifier
// (see Pseudonymizer). Refs are the one local-class value a problem report
// keeps, so the person and the maintainer can tell two connections apart.
func IsRefKey(key string) bool { return strings.HasSuffix(key, ".ref") }

// SetLevel changes the consent level for subsequent exports.
func (e *policyCore) SetLevel(l Level) {
	if l.Valid() {
		e.level.Store(l)
	}
}

// Level returns the current consent level.
func (e *policyCore) Level() Level {
	l, _ := e.level.Load().(Level)
	return l
}

// Stats returns a snapshot of the counters.
func (e *policyCore) Stats() Stats {
	return Stats{
		SpansIn:           e.spansIn.Load(),
		SpansOut:          e.spansOut.Load(),
		SpansUndeclared:   e.spansUndeclared.Load(),
		SpansConsent:      e.spansConsent.Load(),
		SpansSampled:      e.spansSampled.Load(),
		MetricsIn:         e.metricsIn.Load(),
		MetricsOut:        e.metricsOut.Load(),
		MetricsUndeclared: e.metricsUndeclared.Load(),
		MetricsConsent:    e.metricsConsent.Load(),
		MetricsInvalid:    e.metricsInvalid.Load(),
		RecordsIn:         e.recordsIn.Load(),
		RecordsOut:        e.recordsOut.Load(),
		RecordsUndeclared: e.recordsUndeclared.Load(),
		RecordsConsent:    e.recordsConsent.Load(),
		RecordsUnfiltered: e.recordsUnfiltered.Load(),
		AttrsUndeclared:   e.attrsUndeclared.Load(),
		AttrsLocal:        e.attrsLocal.Load(),
		AttrsForbidden:    e.attrsForbidden.Load(),
		AttrsInvalid:      e.attrsInvalid.Load(),
		AttrsPseudonymous: e.attrsPseudonymous.Load(),
		ValuesScrubbed:    e.valuesScrubbed.Load(),
	}
}

func (e *policyCore) drop(reason string, ctr *atomic.Int64, n int) {
	if n <= 0 {
		return
	}
	ctr.Add(int64(n))
	if e.onDrop != nil {
		e.onDrop(reason, n)
	}
}
