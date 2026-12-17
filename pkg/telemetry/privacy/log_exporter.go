package privacy

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkresource "go.opentelemetry.io/otel/sdk/resource"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/registry"
)

// PolicyLogExporter wraps an sdklog.Exporter and enforces the registry and the
// consent level on every log record before it reaches the wrapped exporter.
//
// A record is an event when its event name is declared in the registry; its
// attributes are then checked against that event like a span's. Other records
// are plain log lines.
//
//   - Upload: only events leave, with an empty body (log bodies are local
//     class). At level error only events declared at level error, or records
//     at severity error or above, go; at all every event goes; below error
//     nothing does. Install and session ids are removed.
//   - Local store: everything is kept at every level (essential logs are kept
//     at off too). Forbidden keys are removed; events lose undeclared keys.
//   - Bundle: plain lines and events, bodies scrubbed with the exporter's
//     Scrubber; attributes as for upload, but refs are kept and pseudonymous
//     ids stay.
//
// A record's resource cannot be rewritten, so the logger provider must be
// built with FilterResource; a record whose resource still carries a key the
// policy removes is dropped (DropUnfilteredResource).
type PolicyLogExporter struct {
	policyCore
	next sdklog.Exporter
}

var _ sdklog.Exporter = (*PolicyLogExporter)(nil)

// NewPolicyLogExporter wraps next. opts.Policy is required; SlowThreshold is
// ignored.
func NewPolicyLogExporter(next sdklog.Exporter, opts ExporterOptions) *PolicyLogExporter {
	e := &PolicyLogExporter{next: next}
	e.init(opts)
	e.noPseudonymous = e.dest == DestUpload
	return e
}

// FilterResource returns r with only the keys this exporter's destination
// allows. Build the logger provider with it.
func (e *PolicyLogExporter) FilterResource(r *sdkresource.Resource) *sdkresource.Resource {
	return e.filterResource(r)
}

// ForceFlush flushes the wrapped exporter.
func (e *PolicyLogExporter) ForceFlush(ctx context.Context) error { return e.next.ForceFlush(ctx) }

// Shutdown shuts down the wrapped exporter.
func (e *PolicyLogExporter) Shutdown(ctx context.Context) error { return e.next.Shutdown(ctx) }

// Export filters records and forwards the survivors as clones; the records it
// is given are never changed.
func (e *PolicyLogExporter) Export(ctx context.Context, records []sdklog.Record) error {
	e.recordsIn.Add(int64(len(records)))
	level := e.Level()
	if e.dest == DestUpload && !level.AtLeast(LevelError) {
		e.drop(DropConsent, &e.recordsConsent, len(records))
		return nil
	}
	out := make([]sdklog.Record, 0, len(records))
	for i := range records {
		r := &records[i]
		if event, ok := e.admit(r, level); ok {
			out = append(out, e.filterRecord(r, event))
		}
	}
	if len(out) == 0 {
		return nil
	}
	e.recordsOut.Add(int64(len(out)))
	return e.next.Export(ctx, out)
}

// admit reports whether r may go to this destination, counting the drop when
// it may not, and whether it is a declared event.
func (e *PolicyLogExporter) admit(r *sdklog.Record, level Level) (bool, bool) {
	if !e.resourceFiltered(r.Resource()) {
		e.drop(DropUnfilteredResource, &e.recordsUnfiltered, 1)
		return false, false
	}
	// A log record's scope cannot be rewritten, so one whose scope carries
	// attributes does not leave the machine.
	if sc := r.InstrumentationScope(); e.leaves() && sc.Attributes.Len() > 0 {
		e.drop(DropUnfilteredScope, &e.recordsUnfiltered, 1)
		return false, false
	}
	ev, declared := e.pol.Registry().Events[r.EventName()]
	event := declared && r.EventName() != ""
	if e.dest != DestUpload {
		return event, true
	}
	switch {
	case !event:
		e.drop(DropUndeclaredEvent, &e.recordsUndeclared, 1)
	case ev.Class == registry.ClassLocal:
		e.drop(DropLocalAttribute, &e.recordsUndeclared, 1)
	case level == LevelError && ev.Level != "error" && r.Severity() < log.SeverityError:
		e.drop(DropConsent, &e.recordsConsent, 1)
	default:
		return true, true
	}
	return false, false
}

// resourceFiltered reports whether r already holds only allowed keys.
func (e *PolicyLogExporter) resourceFiltered(r *sdkresource.Resource) bool {
	if r == nil {
		return true
	}
	return e.filterResource(r).Len() == r.Len()
}

func (e *PolicyLogExporter) filterRecord(r *sdklog.Record, event bool) sdklog.Record {
	c := r.Clone()
	var in []attribute.KeyValue
	r.WalkAttributes(func(kv attribute.KeyValue) bool {
		in = append(in, kv)
		return true
	})
	var attrs []attribute.KeyValue
	switch {
	case event:
		attrs = e.filterAttrs(registry.SignalEvent, r.EventName(), in)
	case e.dest == DestLocal:
		attrs = e.dropForbidden(in)
	default:
		attrs = e.declaredOnly(in)
	}
	c.SetAttributes(attrs...)
	switch e.dest {
	case DestLocal:
		// The local store keeps the body as written.
	case DestUpload:
		c.SetBody(attribute.Value{})
	case DestBundle:
		if b := r.Body(); b.Type() == attribute.STRING {
			c.SetBody(attribute.StringValue(e.scrubValue(b.AsString(), e.maxBodyLen())))
		} else if b.Type() != attribute.EMPTY {
			c.SetBody(attribute.Value{})
		}
	}
	return c
}

// defaultMaxBodyLen caps a bundle body when the Scrubber sets no limit.
const defaultMaxBodyLen = 4096

// maxBodyLen caps a scrubbed bundle body: the Scrubber's own limit, else a
// generous fixed one (bodies are previewed by the person before sending).
func (e *PolicyLogExporter) maxBodyLen() int {
	if n := e.scrub.MaxLen(); n > 0 {
		return n
	}
	return defaultMaxBodyLen
}

// dropForbidden removes forbidden keys only: the local store keeps plain log
// lines as they are.
func (e *PolicyLogExporter) dropForbidden(in []attribute.KeyValue) []attribute.KeyValue {
	out := make([]attribute.KeyValue, 0, len(in))
	for _, kv := range in {
		if e.pol.Forbidden(string(kv.Key)) {
			e.drop(DropForbiddenAttribute, &e.attrsForbidden, 1)
			continue
		}
		out = append(out, kv)
	}
	return out
}

// declaredOnly keeps the declared keys of a plain log line, checked by class
// and type, for a bundle.
func (e *PolicyLogExporter) declaredOnly(in []attribute.KeyValue) []attribute.KeyValue {
	out := make([]attribute.KeyValue, 0, len(in))
	for _, kv := range in {
		k := string(kv.Key)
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
