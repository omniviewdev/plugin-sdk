package registry

// Policy is an immutable, lookup-optimised view of a Registry. It answers the
// questions exporters ask on the hot path: is this span/metric/event declared,
// may it carry this attribute key, and may that key leave the machine.
//
// A Policy is safe for concurrent use.
type Policy struct {
	reg       *Registry
	attrs     map[string]*Attribute
	allowed   map[Signal]map[string]map[string]struct{} // signal -> name -> key set
	resource  map[string]struct{}
	forbidden map[string]struct{}
}

// Policy builds the runtime policy for r. r must not be modified afterwards.
func (r *Registry) Policy() *Policy {
	p := &Policy{
		reg:     r,
		attrs:   make(map[string]*Attribute, len(r.Attributes)),
		allowed: make(map[Signal]map[string]map[string]struct{}),
	}
	for k, a := range r.Attributes {
		p.attrs[k] = a
	}
	set := func(keys []string) map[string]struct{} {
		m := make(map[string]struct{}, len(keys))
		for _, k := range keys {
			m[k] = struct{}{}
		}
		return m
	}
	p.allowed[SignalSpan] = map[string]map[string]struct{}{}
	for n, s := range r.Spans {
		p.allowed[SignalSpan][n] = set(s.Attributes)
	}
	p.allowed[SignalMetric] = map[string]map[string]struct{}{}
	for n, m := range r.Metrics {
		p.allowed[SignalMetric][n] = set(m.Attributes)
	}
	p.allowed[SignalEvent] = map[string]map[string]struct{}{}
	for n, e := range r.Events {
		p.allowed[SignalEvent][n] = set(e.Attributes)
	}
	p.resource = set(r.Resource)
	p.forbidden = set(r.Forbidden)
	return p
}

// Registry returns the registry this policy was built from.
func (p *Policy) Registry() *Registry { return p.reg }

// Declared reports whether a span, metric or event name is declared. For
// SignalResource it always reports true (the resource has no name).
func (p *Policy) Declared(sig Signal, name string) bool {
	if sig == SignalResource {
		return true
	}
	_, ok := p.allowed[sig][name]
	return ok
}

// Allowed reports whether attribute key may appear on the named span, metric or
// event. For SignalResource the name is ignored and the resource list is used.
// Forbidden keys are never allowed.
func (p *Policy) Allowed(sig Signal, name, key string) bool {
	if _, bad := p.forbidden[key]; bad {
		return false
	}
	if sig == SignalResource {
		_, ok := p.resource[key]
		return ok
	}
	keys, ok := p.allowed[sig][name]
	if !ok {
		return false
	}
	_, ok = keys[key]
	return ok
}

// Attribute returns the declaration for key.
func (p *Policy) Attribute(key string) (*Attribute, bool) {
	a, ok := p.attrs[key]
	return a, ok
}

// ClassOf returns the data class of key, and false if the key is undeclared.
func (p *Policy) ClassOf(key string) (Class, bool) {
	a, ok := p.attrs[key]
	if !ok {
		return "", false
	}
	return a.Class, true
}

// Uploadable reports whether key may leave the machine at all: it is declared,
// not forbidden, and its class is not local. Whether a pseudonymous key may be
// uploaded on a given signal is decided by the exporter (contract section 3).
func (p *Policy) Uploadable(key string) bool {
	if _, bad := p.forbidden[key]; bad {
		return false
	}
	a, ok := p.attrs[key]
	return ok && a.Class != ClassLocal
}

// Forbidden reports whether key is on the registry's forbidden list.
func (p *Policy) Forbidden(key string) bool {
	_, bad := p.forbidden[key]
	return bad
}

// FromDeclared reports whether v is allowed by a's values_from: a declared
// span name for values_from spans. An attribute without values_from accepts
// any value.
func (p *Policy) FromDeclared(a *Attribute, v string) bool {
	switch a.ValuesFrom {
	case "":
		return true
	case ValuesFromSpans:
		_, ok := p.reg.Spans[v]
		return ok
	default:
		return false
	}
}

// Exponential reports whether the named metric is declared as an exponential
// histogram.
func (p *Policy) Exponential(name string) bool {
	m, ok := p.reg.Metrics[name]
	return ok && m != nil && m.Exponential()
}

// Span returns the span declaration for name.
func (p *Policy) Span(name string) (*Span, bool) {
	s, ok := p.reg.Spans[name]
	return s, ok
}

// UploadableKeys returns every declared key that may leave the machine, sorted.
func (p *Policy) UploadableKeys() []string {
	var out []string
	for _, k := range p.reg.AttributeNames() {
		if p.Uploadable(k) {
			out = append(out, k)
		}
	}
	return out
}
