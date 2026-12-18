package codegen

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/registry"
)

// JSONSchemaID is the $id of the generated frontend span schema.
const JSONSchemaID = "https://omniview.dev/schemas/telemetry/frontend-span.v1.json"

// JSON Schema keywords and types used more than once.
const (
	jsType       = "type"
	jsString     = "string"
	jsNumber     = "number"
	jsObject     = "object"
	jsProperties = "properties"
	jsPattern    = "pattern"
	jsMinimum    = "minimum"
	keyName      = "name"
	keyAttrs     = "attributes"

	// defaultMaxLen caps string attributes that declare no max_len.
	defaultMaxLen = 256
)

func attrSchema(a *registry.Attribute) map[string]any {
	s := map[string]any{"x-class": string(a.Class)}
	switch a.Type {
	case registry.TypeEnum:
		s[jsType] = jsString
		s["enum"] = a.Values
	case registry.TypeString:
		s[jsType] = jsString
		maxLen := a.MaxLen
		if maxLen <= 0 {
			maxLen = defaultMaxLen
		}
		s["maxLength"] = maxLen
	case registry.TypeInt:
		s[jsType] = "integer"
	case registry.TypeBool:
		s[jsType] = "boolean"
	case registry.TypeDouble:
		s[jsType] = jsNumber
	}
	if a.Note != "" {
		s["description"] = a.Note
	}
	return s
}

func frontendSpan(s *registry.Span) bool {
	if len(s.Sources) == 0 {
		return true
	}
	for _, src := range s.Sources {
		if src == "frontend" {
			return true
		}
	}
	return false
}

// JSONSchema renders a draft 2020-12 schema for one span object posted by
// the frontend to the hub: {name, traceId, spanId, parentSpanId,
// startTimeUnixMs, durationMs, status, attributes}. Only spans whose sources
// include "frontend" (or that list no sources) are accepted, and each span
// accepts exactly its declared attributes with their declared types.
func JSONSchema(r *registry.Registry, opts Options) ([]byte, error) {
	opts.defaults()
	defs := map[string]any{}
	used := map[string]bool{}
	var variants []any
	var names []string
	for _, name := range r.SpanNames() {
		s := r.Spans[name]
		if !frontendSpan(s) {
			continue
		}
		names = append(names, name)
		props := map[string]any{}
		for _, k := range s.Attributes {
			props[k] = map[string]any{"$ref": "#/$defs/" + k}
			used[k] = true
		}
		variants = append(variants, map[string]any{
			jsProperties: map[string]any{
				keyName: map[string]any{"const": name},
				keyAttrs: map[string]any{
					jsType:                 jsObject,
					jsProperties:           props,
					"additionalProperties": false,
				},
			},
		})
	}
	for k := range used {
		defs[k] = attrSchema(r.Attributes[k])
	}
	if len(names) == 0 {
		// No span may come from the frontend. "enum" and "oneOf" need
		// non-empty arrays, so reject every instance outright.
		return encodeSchema(map[string]any{
			"$schema":     "https://json-schema.org/draft/2020-12/schema",
			"$id":         JSONSchemaID,
			"title":       "Omniview frontend span",
			"description": fmt.Sprintf(generatedHeader, opts.Source, r.Version),
			"not":         map[string]any{},
		})
	}
	schema := map[string]any{
		"$schema":     "https://json-schema.org/draft/2020-12/schema",
		"$id":         JSONSchemaID,
		"title":       "Omniview frontend span",
		"description": fmt.Sprintf(generatedHeader, opts.Source, r.Version),
		jsType:        jsObject,
		"required":    []string{keyName, "traceId", "spanId", "startTimeUnixMs", "durationMs", keyAttrs},
		jsProperties: map[string]any{
			keyName:           map[string]any{"enum": names},
			"traceId":         map[string]any{jsType: jsString, jsPattern: "^[0-9a-f]{32}$"},
			"spanId":          map[string]any{jsType: jsString, jsPattern: "^[0-9a-f]{16}$"},
			"parentSpanId":    map[string]any{jsType: jsString, jsPattern: "^[0-9a-f]{16}$"},
			"startTimeUnixMs": map[string]any{jsType: jsNumber, jsMinimum: 0},
			"durationMs":      map[string]any{jsType: jsNumber, jsMinimum: 0},
			"status":          map[string]any{"enum": []string{"unset", "ok", "error"}},
			keyAttrs:          map[string]any{jsType: jsObject},
		},
		"additionalProperties": false,
		"oneOf":                variants,
		"$defs":                defs,
	}
	return encodeSchema(schema)
}

// encodeSchema renders schema as indented JSON without HTML escaping.
func encodeSchema(schema map[string]any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(schema); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Catalog renders the markdown catalogue: what Omniview may record, which
// parts may leave the machine, and at which consent level.
func Catalog(r *registry.Registry, opts Options) []byte {
	opts.defaults()
	var b strings.Builder
	fmt.Fprintf(&b, "<!-- "+generatedHeader+" -->\n\n", opts.Source, r.Version)
	catalogIntro(&b)
	catalogResource(&b, r)
	catalogSpans(&b, r)
	catalogMetrics(&b, r)
	catalogEvents(&b, r)
	catalogAttributes(&b, r)
	if len(r.Forbidden) > 0 {
		b.WriteString("\n## Never uploaded\n\n" +
			"These keys are removed wherever they appear, including defaults that OpenTelemetry SDKs add:\n\n")
		for _, k := range sortedCopy(r.Forbidden) {
			fmt.Fprintf(&b, "- `%s`\n", k)
		}
	}
	return []byte(b.String())
}

func catalogIntro(b *strings.Builder) {
	b.WriteString("# Omniview telemetry catalogue\n\n")
	b.WriteString("Everything Omniview may record about its own behaviour. Anything not listed here is dropped\n" +
		"before it is stored or sent. Data is always recorded locally first (unless telemetry is `off`);\n" +
		"what leaves the machine depends on the telemetry level you choose:\n\n")
	b.WriteString("| Level | Uploaded |\n|---|---|\n" +
		"| `off` | nothing, and nothing beyond essential app logs is recorded |\n" +
		"| `local` (default) | nothing |\n" +
		"| `crash` | crash reports, after you preview them |\n" +
		"| `error` | crash reports, error events, and traces that contain an error or a slow operation |\n" +
		"| `all` | the above plus sampled metrics, traces and performance events |\n\n")
	b.WriteString("Data classes: **public** (versions, OS), **technical** (enums, timings, counts, error classes),\n" +
		"**pseudonymous** (random install and session IDs; never on metrics), **local** (raw names, paths,\n" +
		"messages; never uploaded).\n\n")
}

func catalogResource(b *strings.Builder, r *registry.Registry) {
	b.WriteString("## Resource attributes (on every signal)\n\n| Key | Type | Class | Uploaded |\n|---|---|---|---|\n")
	for _, k := range r.Resource {
		a := r.Attributes[k]
		fmt.Fprintf(b, "| `%s` | %s | %s | %s |\n", k, typeLabel(a), a.Class, uploadLabel(a))
	}
}

func catalogSpans(b *strings.Builder, r *registry.Registry) {
	pol := r.Policy()
	b.WriteString("\n## Spans\n\n" +
		"| Span | Sampling | Sources | Uploaded attributes | Local-only attributes | Owner | Expires |\n" +
		"|---|---|---|---|---|---|---|\n")
	for _, n := range r.SpanNames() {
		s := r.Spans[n]
		up, loc := splitKeys(pol, s.Attributes)
		src := "any"
		if len(s.Sources) > 0 {
			src = strings.Join(s.Sources, ", ")
		}
		fmt.Fprintf(b, "| `%s` | %s | %s | %s | %s | %s | %s |\n",
			n, s.Sampling, src, codeList(up), codeList(loc), s.Owner, s.Expires)
	}
}

func catalogMetrics(b *strings.Builder, r *registry.Registry) {
	b.WriteString("\n## Metrics\n\nMetrics never carry install or session IDs.\n\n" +
		"| Metric | Instrument | Unit | Buckets | Attributes | Owner | Expires |\n" +
		"|---|---|---|---|---|---|---|\n")
	for _, n := range r.MetricNames() {
		m := r.Metrics[n]
		buckets := "-"
		switch {
		case len(m.Buckets) > 0:
			buckets = floatList(m.Buckets)
		case m.Exponential():
			buckets = "exponential"
		}
		fmt.Fprintf(b, "| `%s` | %s | `%s` | %s | %s | %s | %s |\n",
			n, m.Instrument, m.Unit, buckets, codeList(m.Attributes), m.Owner, m.Expires)
	}
}

func catalogEvents(b *strings.Builder, r *registry.Registry) {
	b.WriteString("\n## Events\n\n" +
		"The log message body of an event stays local; only its name and attributes may be uploaded.\n\n" +
		"| Event | Level | Class | Attributes |\n|---|---|---|---|\n")
	for _, n := range r.EventNames() {
		e := r.Events[n]
		fmt.Fprintf(b, "| `%s` | %s | %s | %s |\n", n, e.Level, e.Class, codeList(e.Attributes))
	}
}

func catalogAttributes(b *strings.Builder, r *registry.Registry) {
	b.WriteString("\n## Attributes\n\n" +
		"| Key | Type | Values | Class | Uploaded | Owner | Note |\n|---|---|---|---|---|---|---|\n")
	for _, k := range r.AttributeNames() {
		a := r.Attributes[k]
		vals := "-"
		if a.Type == registry.TypeEnum {
			vals = strings.Join(a.Values, ", ")
		}
		fmt.Fprintf(b, "| `%s` | %s | %s | %s | %s | %s | %s |\n",
			k, typeLabel(a), mdEscape(vals), a.Class, uploadLabel(a), a.Owner, mdEscape(a.Note))
	}
}

func typeLabel(a *registry.Attribute) string {
	if a.Type == registry.TypeString && a.MaxLen > 0 {
		return fmt.Sprintf("string (<= %d)", a.MaxLen)
	}
	return string(a.Type)
}

// splitKeys splits keys into those that may be uploaded and those that stay local.
func splitKeys(pol *registry.Policy, keys []string) ([]string, []string) {
	var up, local []string
	for _, k := range keys {
		if pol.Uploadable(k) {
			up = append(up, k)
		} else {
			local = append(local, k)
		}
	}
	return up, local
}

func codeList(keys []string) string {
	if len(keys) == 0 {
		return "-"
	}
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = "`" + k + "`"
	}
	return strings.Join(parts, ", ")
}

func mdEscape(s string) string {
	s = strings.ReplaceAll(s, "|", `\|`)
	s = strings.ReplaceAll(s, "<", `\<`)
	return strings.ReplaceAll(s, "\n", " ")
}
