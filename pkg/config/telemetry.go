package config

import (
	"encoding/json/jsontext"
	strictJSON "encoding/json/v2"
	"errors"
	"fmt"
	"math"
	"path"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
)

// ErrInvalidTelemetry wraps every error of a manifest's telemetry block, from
// decoding as well as validation, so the host can drop the block, count the
// rejection apart from other manifest errors, and still load the plugin.
var ErrInvalidTelemetry = errors.New("invalid telemetry declaration")

// Bounds on a plugin's telemetry declarations. The host caps what a plugin
// page can record by these, whatever the manifest asks for.
const (
	// MaxUITelemetrySpans bounds telemetry.ui.spans.
	MaxUITelemetrySpans = 64
	// MaxUITelemetryMetrics bounds telemetry.ui.metrics.
	MaxUITelemetryMetrics = 64
	// MaxUITelemetryEvents bounds telemetry.ui.events.
	MaxUITelemetryEvents = 64
	// MaxUITelemetryAttributes bounds the attributes of one span, metric or event.
	MaxUITelemetryAttributes = 16
	// MaxUITelemetryEnumValues bounds the values of one enum attribute.
	MaxUITelemetryEnumValues = 32
	// MaxUITelemetryBounds bounds the explicit bucket bounds of one histogram.
	MaxUITelemetryBounds = 20
	// MaxUITelemetryNameLength bounds a declared name, and an attribute key after its "plugin." prefix.
	MaxUITelemetryNameLength = 64
	// MaxUITelemetryEnumValueLength bounds one enum value.
	MaxUITelemetryEnumValueLength = 64

	// maxNameSegments matches the page's name grammar: a first segment and up to five more.
	maxNameSegments = 6
	// maxUnitAnnotation bounds the text inside a {annotation} unit.
	maxUnitAnnotation = 32
	// maxFrontendIDLength matches the page's plugin id grammar.
	maxFrontendIDLength = 64
	// maxSafeInteger is the largest integer a JavaScript number holds exactly (2^53 - 1).
	maxSafeInteger = 1<<53 - 1
)

// UIAttributeKeyPrefix starts every attribute key a plugin page declares.
const UIAttributeKeyPrefix = "plugin."

// UIInstrument is the kind of a metric a plugin page records.
type UIInstrument string

const (
	// UIInstrumentCounter is a monotonic sum.
	UIInstrumentCounter UIInstrument = "counter"
	// UIInstrumentHistogram is a distribution aggregated in the page.
	UIInstrumentHistogram UIInstrument = "histogram"
)

// UIAttributeType is the type of a declared attribute. There is no free string
// type: text a plugin passes never becomes telemetry.
type UIAttributeType string

const (
	// UIAttributeEnum accepts one of the declared values.
	UIAttributeEnum UIAttributeType = "enum"
	// UIAttributeInt accepts an integer from min to max, inclusive.
	UIAttributeInt UIAttributeType = "int"
	// UIAttributeBool accepts true or false.
	UIAttributeBool UIAttributeType = "bool"
)

// TelemetrySpec declares a plugin's telemetry: the registry fragment its
// backend records under, and the spans, metrics and events its pages may record.
type TelemetrySpec struct {
	// Registry is the path of the backend's registry fragment, relative to the plugin root.
	Registry string `json:"registry,omitempty" yaml:"registry,omitempty"`
	// UI declares what the plugin's pages may record. The host names each
	// plugin.<id>.<name> and drops anything undeclared.
	UI *UITelemetrySpec `json:"ui,omitempty" yaml:"ui,omitempty"`
}

// UITelemetrySpec lists the spans, metrics and events a plugin page may record.
// Names are relative: the host prepends "plugin.<id>.".
type UITelemetrySpec struct {
	Spans   []UISpanSpec   `json:"spans,omitempty"   yaml:"spans,omitempty"`
	Metrics []UIMetricSpec `json:"metrics,omitempty" yaml:"metrics,omitempty"`
	Events  []UIEventSpec  `json:"events,omitempty"  yaml:"events,omitempty"`
}

// UISpanSpec declares one span name and the attributes it may carry.
type UISpanSpec struct {
	Name       string            `json:"name"                 yaml:"name"`
	Attributes []UIAttributeSpec `json:"attributes,omitempty" yaml:"attributes,omitempty"`
}

// UIEventSpec declares one event name and the attributes it may carry.
type UIEventSpec struct {
	Name       string            `json:"name"                 yaml:"name"`
	Attributes []UIAttributeSpec `json:"attributes,omitempty" yaml:"attributes,omitempty"`
}

// UIMetricSpec declares one metric. Unit is a short UCUM unit; empty means "1".
// Bounds are a histogram's explicit bucket bounds; empty leaves them to the host.
type UIMetricSpec struct {
	Name       string            `json:"name"                 yaml:"name"`
	Instrument UIInstrument      `json:"instrument"           yaml:"instrument"`
	Unit       string            `json:"unit,omitempty"       yaml:"unit,omitempty"`
	Bounds     []float64         `json:"bounds,omitempty"     yaml:"bounds,omitempty"`
	Attributes []UIAttributeSpec `json:"attributes,omitempty" yaml:"attributes,omitempty"`
}

// UIAttributeSpec declares one attribute. Key is the recorded key and starts
// with "plugin.". An enum lists its Values; an int gives Min and Max.
type UIAttributeSpec struct {
	Key    string          `json:"key"              yaml:"key"`
	Type   UIAttributeType `json:"type"             yaml:"type"`
	Values []string        `json:"values,omitempty" yaml:"values,omitempty"`
	Min    *int64          `json:"min,omitempty"    yaml:"min,omitempty"`
	Max    *int64          `json:"max,omitempty"    yaml:"max,omitempty"`
}

// decodeStrictYAML decodes a mapping with only the listed keys. A misspelled
// key would otherwise drop a declaration, and the page would reject its names.
func decodeStrictYAML[T any](node *yaml.Node, what string, out *T, fields ...string) error {
	if node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("%s must be a mapping", what)
	}
	for i := 0; i < len(node.Content); i += 2 {
		if key := node.Content[i]; !slices.Contains(fields, key.Value) {
			return fmt.Errorf("unknown %s field %q", what, key.Value)
		}
	}
	return node.Decode(out)
}

// UnmarshalYAML rejects unknown fields.
func (s *TelemetrySpec) UnmarshalYAML(node *yaml.Node) error {
	type plain TelemetrySpec
	next := plain(*s)
	next.UI = copyYAMLMapping(s.UI)
	if err := decodeStrictYAML(node, "telemetry", &next, "registry", "ui"); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidTelemetry, err)
	}
	*s = TelemetrySpec(next)
	return nil
}

// UnmarshalYAML rejects unknown fields.
func (s *UITelemetrySpec) UnmarshalYAML(node *yaml.Node) error {
	type plain UITelemetrySpec
	next := plain(*s)
	if err := decodeStrictYAML(node, "telemetry.ui", &next, "spans", "metrics", "events"); err != nil {
		return err
	}
	*s = UITelemetrySpec(next)
	return nil
}

// UnmarshalYAML rejects unknown fields.
func (s *UISpanSpec) UnmarshalYAML(node *yaml.Node) error {
	type plain UISpanSpec
	var next plain
	if err := decodeStrictYAML(node, "telemetry.ui span", &next, "name", "attributes"); err != nil {
		return err
	}
	*s = UISpanSpec(next)
	return nil
}

// UnmarshalYAML rejects unknown fields.
func (s *UIEventSpec) UnmarshalYAML(node *yaml.Node) error {
	type plain UIEventSpec
	var next plain
	if err := decodeStrictYAML(node, "telemetry.ui event", &next, "name", "attributes"); err != nil {
		return err
	}
	*s = UIEventSpec(next)
	return nil
}

// UnmarshalYAML rejects unknown fields.
func (s *UIMetricSpec) UnmarshalYAML(node *yaml.Node) error {
	type plain UIMetricSpec
	var next plain
	if err := decodeStrictYAML(node, "telemetry.ui metric", &next,
		"name", "instrument", "unit", "bounds", "attributes"); err != nil {
		return err
	}
	*s = UIMetricSpec(next)
	return nil
}

// UnmarshalYAML rejects unknown fields.
func (s *UIAttributeSpec) UnmarshalYAML(node *yaml.Node) error {
	type plain UIAttributeSpec
	var next plain
	if err := decodeStrictYAML(node, "telemetry.ui attribute", &next, "key", "type", "values", "min", "max"); err != nil {
		return err
	}
	// yaml.v3 truncates a float into an integer field: 0.5 would decode as 0.
	if node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	for i := 0; i < len(node.Content); i += 2 {
		value := node.Content[i+1]
		if value.Kind == yaml.AliasNode {
			value = value.Alias
		}
		if key := node.Content[i].Value; (key == "min" || key == "max") && value.ShortTag() != "!!int" {
			return fmt.Errorf("telemetry.ui attribute %s must be an integer", key)
		}
	}
	*s = UIAttributeSpec(next)
	return nil
}

// UnmarshalJSON rejects unknown members, repeated members, and null anywhere in
// the block. The nested types have no JSON methods, so the options reach them.
func (s *TelemetrySpec) UnmarshalJSON(data []byte) error {
	type plain TelemetrySpec
	var next plain
	nonNull := strictJSON.UnmarshalFromFunc(func(dec *jsontext.Decoder, _ any) error {
		if dec.PeekKind() == 'n' {
			return errors.New("telemetry declarations must not be null")
		}
		return errors.ErrUnsupported
	})
	if err := strictJSON.Unmarshal(data, &next, strictJSON.RejectUnknownMembers(true),
		strictJSON.WithUnmarshalers(nonNull)); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidTelemetry, err)
	}
	*s = TelemetrySpec(next)
	return nil
}

// jsonNull is the JSON null literal.
const jsonNull = "null"

// telemetryJSONField rejects a repeated telemetry member of the manifest, which
// the standard decoder would otherwise let the last one win.
type telemetryJSONField struct {
	seen  bool
	value *TelemetrySpec
}

func (f *telemetryJSONField) UnmarshalJSON(data []byte) error {
	if f.seen {
		return fmt.Errorf("%w: duplicate telemetry declaration", ErrInvalidTelemetry)
	}
	f.seen = true
	if string(data) == jsonNull {
		return nil
	}
	f.value = new(TelemetrySpec)
	return f.value.UnmarshalJSON(data)
}

func telemetryErrorf(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalidTelemetry}, args...)...)
}

// validate checks the block against the plugin's id and capabilities.
func (s *TelemetrySpec) validate(id string, capabilities []string) error {
	if s == nil {
		return nil
	}
	if s.Registry == "" && s.UI == nil {
		return telemetryErrorf("telemetry must declare registry or ui")
	}
	if s.Registry != "" {
		if !capability.HasBackend(capabilities) {
			return telemetryErrorf("telemetry.registry requires a backend capability")
		}
		if !validRegistryPath(s.Registry) {
			return telemetryErrorf("telemetry.registry %q must be a .yaml or .yml path inside the plugin", s.Registry)
		}
	}
	if s.UI == nil {
		return nil
	}
	if !slices.Contains(capabilities, "ui") {
		return telemetryErrorf("telemetry.ui requires the ui capability")
	}
	if !validFrontendID(id) {
		return telemetryErrorf("telemetry.ui requires a plugin id of lower-case letters, digits, _ and -, got %q", id)
	}
	return s.UI.validate()
}

func (s *UITelemetrySpec) validate() error {
	if len(s.Spans) == 0 && len(s.Metrics) == 0 && len(s.Events) == 0 {
		return telemetryErrorf("telemetry.ui must declare a span, metric or event")
	}
	if len(s.Spans) > MaxUITelemetrySpans {
		return telemetryErrorf("telemetry.ui.spans must have at most %d entries", MaxUITelemetrySpans)
	}
	if len(s.Metrics) > MaxUITelemetryMetrics {
		return telemetryErrorf("telemetry.ui.metrics must have at most %d entries", MaxUITelemetryMetrics)
	}
	if len(s.Events) > MaxUITelemetryEvents {
		return telemetryErrorf("telemetry.ui.events must have at most %d entries", MaxUITelemetryEvents)
	}
	for i, span := range s.Spans {
		at := fmt.Sprintf("telemetry.ui.spans[%d]", i)
		if slices.ContainsFunc(s.Spans[:i], func(o UISpanSpec) bool { return o.Name == span.Name }) {
			return telemetryErrorf("%s: duplicate span name %q", at, span.Name)
		}
		if err := validateDeclared(at, span.Name, span.Attributes); err != nil {
			return err
		}
	}
	for i, event := range s.Events {
		at := fmt.Sprintf("telemetry.ui.events[%d]", i)
		if slices.ContainsFunc(s.Events[:i], func(o UIEventSpec) bool { return o.Name == event.Name }) {
			return telemetryErrorf("%s: duplicate event name %q", at, event.Name)
		}
		if err := validateDeclared(at, event.Name, event.Attributes); err != nil {
			return err
		}
	}
	for i := range s.Metrics {
		at := fmt.Sprintf("telemetry.ui.metrics[%d]", i)
		metric := &s.Metrics[i]
		// Counters and histograms share one name space in the page's aggregator.
		if slices.ContainsFunc(s.Metrics[:i], func(o UIMetricSpec) bool { return o.Name == metric.Name }) {
			return telemetryErrorf("%s: duplicate metric name %q", at, metric.Name)
		}
		if err := metric.validate(at); err != nil {
			return err
		}
	}
	return nil
}

func (s *UIMetricSpec) validate(at string) error {
	if err := validateDeclared(at, s.Name, s.Attributes); err != nil {
		return err
	}
	switch s.Instrument {
	case UIInstrumentCounter:
		if len(s.Bounds) > 0 {
			return telemetryErrorf("%s %q: bounds are only for a histogram", at, s.Name)
		}
	case UIInstrumentHistogram:
		if err := validateBounds(s.Bounds); err != nil {
			return telemetryErrorf("%s %q: %w", at, s.Name, err)
		}
	default:
		return telemetryErrorf("%s %q: instrument must be counter or histogram, got %q", at, s.Name, s.Instrument)
	}
	if s.Unit != "" && !validUIUnit(s.Unit) {
		return telemetryErrorf("%s %q: unit %q must be 1, %%, ms, s, By or a {annotation} of lower-case letters and _",
			at, s.Name, s.Unit)
	}
	return nil
}

func validateBounds(bounds []float64) error {
	if len(bounds) > MaxUITelemetryBounds {
		return fmt.Errorf("bounds must have at most %d entries", MaxUITelemetryBounds)
	}
	for i, bound := range bounds {
		if math.IsNaN(bound) || math.IsInf(bound, 0) {
			return errors.New("bounds must be finite")
		}
		if i > 0 && bound <= bounds[i-1] {
			return errors.New("bounds must be strictly increasing")
		}
	}
	return nil
}

// validateDeclared checks a span, metric or event name and its attributes.
func validateDeclared(at, name string, attributes []UIAttributeSpec) error {
	if !validUIName(name) {
		return telemetryErrorf("%s: invalid name %q: use 1 to %d dotted segments of [a-z0-9_], at most %d bytes, "+
			"starting with a letter and not with plugin. or omniview. (the host prepends plugin.<id>.)",
			at, name, maxNameSegments, MaxUITelemetryNameLength)
	}
	if len(attributes) > MaxUITelemetryAttributes {
		return telemetryErrorf("%s %q: at most %d attributes", at, name, MaxUITelemetryAttributes)
	}
	for i := range attributes {
		attribute := &attributes[i]
		if slices.ContainsFunc(attributes[:i], func(o UIAttributeSpec) bool { return o.Key == attribute.Key }) {
			return telemetryErrorf("%s %q: duplicate attribute %q", at, name, attribute.Key)
		}
		if err := attribute.validate(); err != nil {
			return telemetryErrorf("%s %q: %w", at, name, err)
		}
	}
	return nil
}

func (s *UIAttributeSpec) validate() error {
	rest, ok := strings.CutPrefix(s.Key, UIAttributeKeyPrefix)
	if !ok || !validUIName(rest) {
		return fmt.Errorf("invalid attribute key %q: use %s followed by a name of dotted [a-z0-9_] segments", s.Key,
			UIAttributeKeyPrefix)
	}
	switch s.Type {
	case UIAttributeEnum:
		if s.Min != nil || s.Max != nil {
			return fmt.Errorf("attribute %q: an enum takes no min or max", s.Key)
		}
		return validateEnumValues(s.Key, s.Values)
	case UIAttributeInt:
		if len(s.Values) > 0 {
			return fmt.Errorf("attribute %q: an int takes no values", s.Key)
		}
		if s.Min == nil || s.Max == nil {
			return fmt.Errorf("attribute %q: an int needs min and max", s.Key)
		}
		if *s.Min < -maxSafeInteger || *s.Max > maxSafeInteger || *s.Min > *s.Max {
			return fmt.Errorf("attribute %q: min and max must be ordered and within ±(2^53-1)", s.Key)
		}
	case UIAttributeBool:
		if len(s.Values) > 0 || s.Min != nil || s.Max != nil {
			return fmt.Errorf("attribute %q: a bool takes no values, min or max", s.Key)
		}
	default:
		return fmt.Errorf("attribute %q: type must be enum, int or bool, got %q", s.Key, s.Type)
	}
	return nil
}

func validateEnumValues(key string, values []string) error {
	if len(values) == 0 || len(values) > MaxUITelemetryEnumValues {
		return fmt.Errorf("attribute %q: an enum needs 1 to %d values", key, MaxUITelemetryEnumValues)
	}
	for i, value := range values {
		if !validEnumValue(value) {
			return fmt.Errorf("attribute %q: invalid enum value %q: use up to %d of [a-z0-9_.+-], starting with "+
				"a letter or digit", key, value, MaxUITelemetryEnumValueLength)
		}
		if slices.Contains(values[:i], value) {
			return fmt.Errorf("attribute %q: duplicate enum value %q", key, value)
		}
	}
	return nil
}

func isLowerDigit(r rune) bool { return r >= 'a' && r <= 'z' || r >= '0' && r <= '9' }

// validUIName matches the page's name grammar, /^[a-z][a-z0-9_]*(\.[a-z0-9_]+){0,5}$/,
// and rejects names under the host's prefixes.
func validUIName(name string) bool {
	if name == "" || len(name) > MaxUITelemetryNameLength || name[0] < 'a' || name[0] > 'z' {
		return false
	}
	segments := strings.Split(name, ".")
	if len(segments) > maxNameSegments || segments[0] == "plugin" || segments[0] == "omniview" {
		return false
	}
	for _, segment := range segments {
		if segment == "" || strings.ContainsFunc(segment, func(r rune) bool {
			return !isLowerDigit(r) && r != '_'
		}) {
			return false
		}
	}
	return true
}

// validEnumValue matches the registry's enum value grammar, /^[a-z0-9][a-z0-9_.+-]*$/.
func validEnumValue(value string) bool {
	if value == "" || len(value) > MaxUITelemetryEnumValueLength || !isLowerDigit(rune(value[0])) {
		return false
	}
	return !strings.ContainsFunc(value, func(r rune) bool {
		return !isLowerDigit(r) && !strings.ContainsRune("_.+-", r)
	})
}

// validUIUnit admits a short, conservative subset of the registry's UCUM units.
func validUIUnit(unit string) bool {
	switch unit {
	case "1", "%", "ms", "s", "By":
		return true
	}
	annotation, ok := strings.CutPrefix(unit, "{")
	if !ok {
		return false
	}
	annotation, ok = strings.CutSuffix(annotation, "}")
	return ok && annotation != "" && len(annotation) <= maxUnitAnnotation &&
		!strings.ContainsFunc(annotation, func(r rune) bool { return (r < 'a' || r > 'z') && r != '_' })
}

// validFrontendID matches the page's plugin id grammar, /^[a-z0-9][a-z0-9_-]{0,63}$/.
// It has no dot, so plugin.<id>.<name> cannot collide across plugins.
func validFrontendID(id string) bool {
	if id == "" || len(id) > maxFrontendIDLength || !isLowerDigit(rune(id[0])) {
		return false
	}
	return !strings.ContainsFunc(id, func(r rune) bool {
		return !isLowerDigit(r) && r != '_' && r != '-'
	})
}

// validRegistryPath checks a canonical bundle path to a YAML file.
func validRegistryPath(file string) bool {
	if !ValidCheckPackPath(file) {
		return false
	}
	name := path.Base(file)
	ext := path.Ext(name)
	return (ext == ".yaml" || ext == ".yml") && name != ext
}
