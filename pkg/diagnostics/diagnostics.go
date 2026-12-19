// Package diagnostics lets a plugin publish a small, bounded set of in-process
// measurements. The host pulls them through the PluginLifecycle GetDiagnostics
// RPC and merges them into its own diagnostics collector.
//
// The package is deliberately narrow so a plugin cannot leak data or flood the
// host: attribute keys are a closed enum, attribute values and metric names are
// pattern-checked, and the number of metrics, series per metric and attributes
// per series is capped. Observations that break a rule are dropped (never
// clamped) and flag the next snapshot as truncated. Never record resource
// names, queries, identifiers, error text or credentials as attribute values.
package diagnostics

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/trace"

	lifecyclepb "github.com/omniviewdev/plugin-sdk/proto/v1/lifecycle"
)

// Metric names live under omniview.plugin.self. so they can never collide with
// host-owned omniview.plugin.* metrics.

// Wire limits. Hosts enforce the same limits and drop nonconforming data.
const (
	// SchemaVersion is the newest payload schema this package produces.
	SchemaVersion = 2
	// LegacySchemaVersion is the schema a host that does not negotiate gets.
	LegacySchemaVersion = 1
	// LegacyMaxMetrics is the metric limit of a schema 1 host.
	LegacyMaxMetrics = 24
	// MaxMetrics is the default metric budget of a schema 2 host.
	MaxMetrics = 32
	// MaxGrantedMetrics is the most metrics a host can grant. A registry holds
	// at most this many instruments; a snapshot holds only the granted budget.
	MaxGrantedMetrics = 48
	MaxPoints         = 16
	MaxAttrs          = 4
	MaxBounds         = 16
	// MaxExpBuckets bounds the buckets of one exponential histogram series. A
	// wider range lowers the scale.
	MaxExpBuckets = 64
	// expStartScale is the scale an exponential series starts at.
	expStartScale = 3
	// RuntimeSlots is the number of reserved runtime metrics, outside the budget.
	RuntimeSlots = 3
)

// halfMantissa is the fraction math.Frexp returns for an exact power of two.
const (
	halfMantissa = 0.5
	nsPerMs      = 1e6
	// pauseRing is the length of runtime.MemStats.PauseNs.
	pauseRing = 256
)

// Reserved runtime metric names. A schema 2 snapshot always carries them and
// registrations under RuntimePrefix are refused.
const (
	RuntimePrefix     = "omniview.plugin.self.runtime."
	RuntimeGoroutines = RuntimePrefix + "goroutines"
	RuntimeHeap       = RuntimePrefix + "heap"
	RuntimeGCPause    = RuntimePrefix + "gc_pause"
)

// Key is a closed set of attribute keys.
type Key = lifecyclepb.DiagKey

// Allowed attribute keys.
const (
	KeyOperation = lifecyclepb.DiagKey_DIAG_KEY_OPERATION
	KeyOutcome   = lifecyclepb.DiagKey_DIAG_KEY_OUTCOME
	KeyPhase     = lifecyclepb.DiagKey_DIAG_KEY_PHASE
	KeyState     = lifecyclepb.DiagKey_DIAG_KEY_STATE
	KeyReason    = lifecyclepb.DiagKey_DIAG_KEY_REASON
	KeyCache     = lifecyclepb.DiagKey_DIAG_KEY_CACHE
	KeyQueue     = lifecyclepb.DiagKey_DIAG_KEY_QUEUE
	KeyDirection = lifecyclepb.DiagKey_DIAG_KEY_DIRECTION
	KeyEvent     = lifecyclepb.DiagKey_DIAG_KEY_EVENT
	// The class keys are sent only to schema 2 hosts. A snapshot for a schema 1
	// host leaves out any point that carries one.
	KeyKindClass   = lifecyclepb.DiagKey_DIAG_KEY_KIND_CLASS
	KeyVerbClass   = lifecyclepb.DiagKey_DIAG_KEY_VERB_CLASS
	KeyReasonClass = lifecyclepb.DiagKey_DIAG_KEY_REASON_CLASS
)

// Attr is one attribute of a series. Values must match ^[a-z][a-z0-9_]{0,31}$.
type Attr struct {
	Key   Key
	Value string
}

var (
	namePattern  = regexp.MustCompile(`^omniview\.plugin\.self\.[a-z0-9_.]{1,72}$`)
	valuePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	// unitPattern accepts case-sensitive UCUM atoms and annotations such as
	// ms, By, KiBy, Cel, By/s, %, 1 and {call}.
	unitPattern = regexp.MustCompile(`^[A-Za-z0-9_{}/.%]{0,24}$`)
)

// ValidName reports whether name is an allowed metric name.
func ValidName(name string) bool { return namePattern.MatchString(name) }

// ValidValue reports whether value is an allowed attribute value.
func ValidValue(value string) bool { return valuePattern.MatchString(value) }

// ValidUnit reports whether unit is an allowed unit string.
func ValidUnit(unit string) bool { return unitPattern.MatchString(unit) }

// ValidKey reports whether key is one of the closed attribute keys.
func ValidKey(key Key) bool {
	return key >= KeyOperation && key <= KeyReasonClass
}

// schema2Key reports whether key exists only in schema 2.
func schema2Key(key Key) bool { return key > KeyEvent }

var (
	// ErrInvalidMetric means a name, unit or bucket layout was rejected.
	ErrInvalidMetric = errors.New("invalid diagnostics metric")
	// ErrTooManyMetrics means the registry already holds MaxMetrics metrics.
	ErrTooManyMetrics = errors.New("too many diagnostics metrics")
)

type series struct {
	attrs   []*lifecyclepb.DiagAttr
	counter uint64
	gauge   float64
	count   uint64
	sum     float64
	buckets []uint64

	// Exponential histograms.
	scale  int32
	zero   uint64
	offset int32
	counts []uint64

	// Slowest sampled observation since the last snapshot.
	exemplar *exemplar
}

type exemplar struct {
	traceID trace.TraceID
	spanID  trace.SpanID
	value   float64
	at      time.Time
}

type instrument struct {
	registry *Registry
	name     string
	unit     string
	kind     lifecyclepb.DiagKind
	bounds   []float64
	exp      bool
	seq      int

	mu     sync.Mutex
	series map[string]*series
}

// Registry holds a plugin's instruments. Use Default for the process registry.
type Registry struct {
	mu        sync.Mutex
	metrics   map[string]*instrument
	truncated bool
	start     time.Time
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{metrics: map[string]*instrument{}, start: time.Now()}
}

var defaultRegistry = NewRegistry()

// Default returns the process-wide registry served by the SDK lifecycle service.
func Default() *Registry { return defaultRegistry }

func (r *Registry) markTruncated() {
	r.mu.Lock()
	r.truncated = true
	r.mu.Unlock()
}

func (r *Registry) register(
	name, unit string, kind lifecyclepb.DiagKind, bounds []float64, exp bool,
) (*instrument, error) {
	if !ValidName(name) || !ValidUnit(unit) || strings.HasPrefix(name, RuntimePrefix) {
		return nil, fmt.Errorf("%w: %q", ErrInvalidMetric, name)
	}
	if kind == lifecyclepb.DiagKind_DIAG_KIND_HISTOGRAM && !exp {
		if len(bounds) == 0 || len(bounds) > MaxBounds {
			return nil, fmt.Errorf("%w: %q needs 1..%d bounds", ErrInvalidMetric, name, MaxBounds)
		}
		for i, b := range bounds {
			if math.IsNaN(b) || math.IsInf(b, 0) || (i > 0 && b <= bounds[i-1]) {
				return nil, fmt.Errorf("%w: %q bounds must be finite and increasing", ErrInvalidMetric, name)
			}
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if existing, ok := r.metrics[name]; ok {
		if existing.kind != kind || existing.unit != unit || existing.exp != exp || !equalFloats(existing.bounds, bounds) {
			return nil, fmt.Errorf("%w: %q already registered differently", ErrInvalidMetric, name)
		}
		return existing, nil
	}
	if len(r.metrics) >= MaxGrantedMetrics {
		return nil, ErrTooManyMetrics
	}
	in := &instrument{
		registry: r, name: name, unit: unit, kind: kind, exp: exp, seq: len(r.metrics),
		bounds: append([]float64(nil), bounds...), series: map[string]*series{},
	}
	r.metrics[name] = in
	return in, nil
}

func equalFloats(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// normalize validates attrs and returns them sorted by key plus a series key.
func normalize(attrs []Attr) ([]*lifecyclepb.DiagAttr, string, bool) {
	if len(attrs) > MaxAttrs {
		return nil, "", false
	}
	sorted := make([]Attr, len(attrs))
	copy(sorted, attrs)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Key < sorted[j].Key })
	out := make([]*lifecyclepb.DiagAttr, len(sorted))
	var id strings.Builder
	for i, a := range sorted {
		if !ValidKey(a.Key) || !ValidValue(a.Value) || (i > 0 && sorted[i-1].Key == a.Key) {
			return nil, "", false
		}
		out[i] = &lifecyclepb.DiagAttr{Key: a.Key, Value: a.Value}
		fmt.Fprintf(&id, "%d=%s;", a.Key, a.Value)
	}
	return out, id.String(), true
}

// locate finds or creates the series. The caller holds in.mu.
func (in *instrument) locate(attrs []Attr) *series {
	normalized, id, ok := normalize(attrs)
	if !ok {
		in.registry.markTruncated()
		return nil
	}
	if s, exists := in.series[id]; exists {
		return s
	}
	if len(in.series) >= MaxPoints {
		in.registry.markTruncated()
		return nil
	}
	s := &series{attrs: normalized}
	if in.kind == lifecyclepb.DiagKind_DIAG_KIND_HISTOGRAM && !in.exp {
		s.buckets = make([]uint64, len(in.bounds)+1)
	}
	in.series[id] = s
	return s
}

// Counter is a monotonically increasing total. A nil Counter ignores calls.
type Counter struct{ in *instrument }

// Counter registers or returns a counter.
func (r *Registry) Counter(name, unit string) (*Counter, error) {
	in, err := r.register(name, unit, lifecyclepb.DiagKind_DIAG_KIND_COUNTER, nil, false)
	if err != nil {
		return nil, err
	}
	return &Counter{in: in}, nil
}

// Add increases the counter, saturating at the maximum uint64.
func (c *Counter) Add(delta uint64, attrs ...Attr) {
	if c == nil {
		return
	}
	c.in.mu.Lock()
	defer c.in.mu.Unlock()
	if s := c.in.locate(attrs); s != nil {
		if math.MaxUint64-s.counter < delta {
			s.counter = math.MaxUint64
		} else {
			s.counter += delta
		}
	}
}

// Gauge is a current value. A nil Gauge ignores calls.
type Gauge struct{ in *instrument }

// Gauge registers or returns a gauge.
func (r *Registry) Gauge(name, unit string) (*Gauge, error) {
	in, err := r.register(name, unit, lifecyclepb.DiagKind_DIAG_KIND_GAUGE, nil, false)
	if err != nil {
		return nil, err
	}
	return &Gauge{in: in}, nil
}

// Set replaces the value. Non-finite values are dropped.
func (g *Gauge) Set(value float64, attrs ...Attr) {
	if g == nil {
		return
	}
	g.in.mu.Lock()
	defer g.in.mu.Unlock()
	if math.IsNaN(value) || math.IsInf(value, 0) {
		g.in.registry.markTruncated()
		return
	}
	if s := g.in.locate(attrs); s != nil {
		s.gauge = value
	}
}

// Histogram is a cumulative distribution. A nil Histogram ignores calls.
type Histogram struct{ in *instrument }

// Histogram registers or returns a histogram with 1..MaxBounds increasing bounds.
func (r *Registry) Histogram(name, unit string, bounds []float64) (*Histogram, error) {
	in, err := r.register(name, unit, lifecyclepb.DiagKind_DIAG_KIND_HISTOGRAM, bounds, false)
	if err != nil {
		return nil, err
	}
	return &Histogram{in: in}, nil
}

// ExpHistogram registers or returns an exponential histogram: it needs no
// bounds. A schema 2 host gets the buckets as they are; a schema 1 host gets
// explicit bounds derived from them. Only positive values and zero count;
// negative values are dropped.
func (r *Registry) ExpHistogram(name, unit string) (*Histogram, error) {
	in, err := r.register(name, unit, lifecyclepb.DiagKind_DIAG_KIND_HISTOGRAM, nil, true)
	if err != nil {
		return nil, err
	}
	return &Histogram{in: in}, nil
}

// Observe records one value. Non-finite values are dropped.
func (h *Histogram) Observe(value float64, attrs ...Attr) {
	if h == nil {
		return
	}
	h.record(value, attrs, nil)
}

// RecordContext records one value like Observe. When ctx holds a sampled span,
// the observation can become the exemplar of its series: the slowest (largest)
// sampled observation since the last snapshot wins.
func (h *Histogram) RecordContext(ctx context.Context, value float64, attrs ...Attr) {
	if h == nil {
		return
	}
	var sc *trace.SpanContext
	if c := trace.SpanContextFromContext(ctx); c.IsValid() && c.IsSampled() {
		sc = &c
	}
	h.record(value, attrs, sc)
}

func (h *Histogram) record(value float64, attrs []Attr, sc *trace.SpanContext) {
	in := h.in
	in.mu.Lock()
	defer in.mu.Unlock()
	if math.IsNaN(value) || math.IsInf(value, 0) || (in.exp && value < 0) {
		in.registry.markTruncated()
		return
	}
	s := in.locate(attrs)
	if s == nil {
		return
	}
	if in.exp {
		s.observeExp(value)
	} else {
		s.buckets[sort.SearchFloat64s(in.bounds, value)]++ // first bound >= value (le semantics)
	}
	s.count++
	s.sum += value
	if sc != nil && (s.exemplar == nil || value >= s.exemplar.value) {
		s.exemplar = &exemplar{traceID: sc.TraceID(), spanID: sc.SpanID(), value: value, at: time.Now()}
	}
}

// observeExp adds a non-negative value to the exponential buckets.
func (s *series) observeExp(value float64) {
	if value == 0 {
		s.zero++
		return
	}
	if s.counts == nil {
		s.scale = expStartScale
	}
	idx := expIndex(value, s.scale)
	if len(s.counts) == 0 {
		s.offset, s.counts = idx, []uint64{1}
		return
	}
	for int(max(s.end(), idx)-min(s.offset, idx))+1 > MaxExpBuckets {
		s.scale--
		s.offset, s.counts = halve(s.offset, s.counts)
		idx = expIndex(value, s.scale)
	}
	if idx < s.offset {
		grown := make([]uint64, int(s.offset-idx)+len(s.counts))
		copy(grown[s.offset-idx:], s.counts)
		s.offset, s.counts = idx, grown
	} else if need := int(idx-s.offset) + 1; need > len(s.counts) {
		s.counts = append(s.counts, make([]uint64, need-len(s.counts))...)
	}
	s.counts[idx-s.offset]++
}

// end is the index of the last bucket. The bucket count never exceeds
// MaxExpBuckets, so the conversion cannot overflow.
func (s *series) end() int32 {
	return s.offset + int32(len(s.counts)) - 1 //nolint:gosec // at most MaxExpBuckets buckets
}

// expIndex returns the bucket (base^i, base^(i+1)] holding value, base = 2^(2^-scale).
func expIndex(value float64, scale int32) int32 {
	frac, exp := math.Frexp(value) // value = frac * 2^exp, frac in [0.5, 1)
	lg := math.Log2(frac) + float64(exp)
	if frac == halfMantissa { // exact power of two: avoid rounding at the bucket edge
		lg = float64(exp - 1)
	}
	return int32(math.Ceil(math.Ldexp(lg, int(scale)))) - 1
}

// halve merges neighbouring buckets: it lowers the scale by one.
func halve(offset int32, counts []uint64) (int32, []uint64) {
	next := offset >> 1
	last := offset + int32(len(counts)) - 1 //nolint:gosec // at most MaxExpBuckets buckets
	out := make([]uint64, int(last>>1-next)+1)
	for i, c := range counts {
		out[(offset+int32(i))>>1-next] += c
	}
	return next, out
}

// Options selects what a snapshot holds.
type Options struct {
	// Schema is the payload schema the host understands. Zero means 1.
	Schema uint32
	// Budget is the metric slots the host granted. Zero means the schema's
	// default; it is capped at MaxGrantedMetrics. Schema 1 always uses
	// LegacyMaxMetrics.
	Budget uint32
}

// SchemaFor returns the schema to serve a host that understands up to max.
func SchemaFor(hostMax uint32) uint32 {
	return min(max(hostMax, LegacySchemaVersion), SchemaVersion)
}

// StartUnixNano is when this registry was created; it changes on restart.
func (r *Registry) StartUnixNano() int64 { return r.start.UnixNano() }

// Snapshot copies current state for a schema 1 host.
func (r *Registry) Snapshot() ([]*lifecyclepb.DiagMetric, bool) {
	return r.SnapshotFor(Options{})
}

// SnapshotFor copies current state. Metrics without points are omitted, so an
// unobserved instrument is absent rather than reported as zero. Metrics past
// the budget are left out, latest registered first, and flag the snapshot as
// truncated. Schema 2 adds exponential buckets, exemplars and the reserved
// runtime metrics; for schema 1, exponential histograms become explicit bounds
// and points with a schema 2 attribute key are left out. A snapshot takes the
// exemplars: the next one starts empty. It is safe for concurrent use and
// holds each instrument lock only while copying.
func (r *Registry) SnapshotFor(opts Options) ([]*lifecyclepb.DiagMetric, bool) {
	v2 := opts.Schema >= SchemaVersion
	budget := int(opts.Budget)
	switch {
	case !v2:
		budget = LegacyMaxMetrics
	case budget == 0:
		budget = MaxMetrics
	default:
		budget = min(budget, MaxGrantedMetrics)
	}
	r.mu.Lock()
	instruments := make([]*instrument, 0, len(r.metrics))
	for _, in := range r.metrics {
		instruments = append(instruments, in)
	}
	truncated := r.truncated
	r.mu.Unlock()
	sort.Slice(instruments, func(i, j int) bool { return instruments[i].seq < instruments[j].seq })
	out := make([]*lifecyclepb.DiagMetric, 0, len(instruments)+RuntimeSlots)
	for _, in := range instruments {
		metric, dropped := in.snapshot(v2)
		truncated = truncated || dropped
		if metric == nil {
			continue
		}
		if len(out) >= budget {
			truncated = true
			continue
		}
		out = append(out, metric)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].GetName() < out[j].GetName() })
	if v2 {
		out = append(out, runtimeMetrics()...)
	}
	return out, truncated
}

// snapshot copies one instrument. It reports whether points were left out.
func (in *instrument) snapshot(v2 bool) (*lifecyclepb.DiagMetric, bool) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if len(in.series) == 0 {
		return nil, false
	}
	metric := &lifecyclepb.DiagMetric{
		Name: in.name, Unit: in.unit, Kind: in.kind,
		Points: make([]*lifecyclepb.DiagPoint, 0, len(in.series)),
	}
	ids := make([]string, 0, len(in.series))
	for id := range in.series {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	dropped := false
	for _, id := range ids {
		s := in.series[id]
		if !v2 && hasSchema2Key(s.attrs) {
			dropped = true
			continue
		}
		p := &lifecyclepb.DiagPoint{Attrs: s.attrs}
		switch in.kind {
		case lifecyclepb.DiagKind_DIAG_KIND_UNSPECIFIED:
		case lifecyclepb.DiagKind_DIAG_KIND_COUNTER:
			p.Value = float64(s.counter)
		case lifecyclepb.DiagKind_DIAG_KIND_GAUGE:
			p.Value = s.gauge
		case lifecyclepb.DiagKind_DIAG_KIND_HISTOGRAM:
			p.Count, p.Sum = s.count, s.sum
			switch {
			case !in.exp:
				p.Bounds = append([]float64(nil), in.bounds...)
				p.BucketCounts = append([]uint64(nil), s.buckets...)
			case v2:
				p.Exp = &lifecyclepb.DiagExpHistogram{
					Scale: s.scale, ZeroCount: s.zero, Offset: s.offset, Counts: append([]uint64(nil), s.counts...),
				}
			default:
				p.Bounds, p.BucketCounts = s.explicit()
			}
			if v2 && s.exemplar != nil {
				e := s.exemplar
				p.Exemplar = &lifecyclepb.DiagExemplar{
					TraceId: e.traceID[:], SpanId: e.spanID[:], Value: e.value, TimeUnixNs: e.at.UnixNano(),
				}
			}
			s.exemplar = nil
		}
		metric.Points = append(metric.Points, p)
	}
	if len(metric.GetPoints()) == 0 {
		return nil, dropped
	}
	return metric, dropped
}

func hasSchema2Key(attrs []*lifecyclepb.DiagAttr) bool {
	for _, a := range attrs {
		if schema2Key(a.GetKey()) {
			return true
		}
	}
	return false
}

// explicit converts exponential buckets to explicit bounds for a schema 1
// host: one bound per bucket upper edge, at most MaxBounds, plus the overflow
// bucket. Zeros count in the first bucket.
func (s *series) explicit() ([]float64, []uint64) {
	scale, offset, counts := s.scale, s.offset, s.counts
	for len(counts) > MaxBounds {
		scale--
		offset, counts = halve(offset, counts)
	}
	if len(counts) == 0 {
		return []float64{1}, []uint64{s.zero, 0}
	}
	bounds := make([]float64, len(counts))
	buckets := make([]uint64, len(counts)+1)
	for i, c := range counts {
		bounds[i] = math.Exp2(math.Ldexp(float64(offset)+float64(i)+1, -int(scale)))
		buckets[i] = c
	}
	buckets[0] += s.zero
	return bounds, buckets
}

// runtimeMetrics reports the reserved runtime slots.
func runtimeMetrics() []*lifecyclepb.DiagMetric {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	var pause float64
	if m.NumGC > 0 {
		pause = float64(m.PauseNs[(m.NumGC+pauseRing-1)%pauseRing]) / nsPerMs
	}
	gauge := func(name, unit string, v float64) *lifecyclepb.DiagMetric {
		return &lifecyclepb.DiagMetric{Name: name, Unit: unit, Kind: lifecyclepb.DiagKind_DIAG_KIND_GAUGE,
			Points: []*lifecyclepb.DiagPoint{{Value: v}}}
	}
	return []*lifecyclepb.DiagMetric{
		gauge(RuntimeGCPause, "ms", pause),
		gauge(RuntimeGoroutines, "{goroutine}", float64(runtime.NumGoroutine())),
		gauge(RuntimeHeap, "By", float64(m.HeapAlloc)),
	}
}

// BuildInfo returns the plugin, SDK and Go versions for a schema 2 response.
func BuildInfo(pluginVersion string) *lifecyclepb.DiagBuildInfo {
	return &lifecyclepb.DiagBuildInfo{PluginVersion: pluginVersion, SdkVersion: sdkVersion(), GoVersion: runtime.Version()}
}

const sdkModule = "github.com/omniviewdev/plugin-sdk"

func sdkVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	if info.Main.Path == sdkModule && info.Main.Version != "" {
		return info.Main.Version
	}
	for _, d := range info.Deps {
		if d.Path == sdkModule {
			if d.Replace != nil && d.Replace.Version != "" {
				return d.Replace.Version
			}
			return d.Version
		}
	}
	return "devel"
}
