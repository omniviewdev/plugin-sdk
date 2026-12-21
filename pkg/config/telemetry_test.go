package config_test

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
)

// The manifest form from plan 03 §2.13.
//
//nolint:lll // verbatim
const planTelemetry = `telemetry:
  registry: telemetry/registry.yaml
  ui:
    spans:   [{name: logs.search, attributes: [{key: plugin.result_bucket, type: enum, values: ["0","1","2-10","11+"]}]}]
    metrics: [{name: logs.render, instrument: histogram, unit: ms}]
    events:  [{name: watch.reset}]
`

const telemetryHeader = "id: logs\ncapabilities: [ui, log.v2]\n"

func planTelemetrySpec() *config.TelemetrySpec {
	return &config.TelemetrySpec{
		Registry: "telemetry/registry.yaml",
		UI: &config.UITelemetrySpec{
			Spans: []config.UISpanSpec{{Name: "logs.search", Attributes: []config.UIAttributeSpec{{
				Key: "plugin.result_bucket", Type: config.UIAttributeEnum, Values: []string{"0", "1", "2-10", "11+"},
			}}}},
			Metrics: []config.UIMetricSpec{{Name: "logs.render", Instrument: config.UIInstrumentHistogram, Unit: "ms"}},
			Events:  []config.UIEventSpec{{Name: "watch.reset"}},
		},
	}
}

// ui is a manifest with the given telemetry.ui block.
func ui(block string) string { return telemetryHeader + "telemetry: {ui: " + block + "}\n" }

func loadTelemetry(manifest string) (config.PluginMeta, error) {
	var meta config.PluginMeta
	err := meta.Load(strings.NewReader(manifest))
	return meta, err
}

func TestTelemetryPlanExample(t *testing.T) {
	meta, err := loadTelemetry(telemetryHeader + planTelemetry)
	require.NoError(t, err)
	require.NoError(t, meta.Validate())
	require.Equal(t, planTelemetrySpec(), meta.Telemetry)
}

// The frontend reads the manifest through the host's JSON, which keeps the
// manifest's snake_case keys and omits what the manifest leaves out.
func TestTelemetryJSONShape(t *testing.T) {
	wire, err := json.Marshal(config.PluginMeta{ID: "logs", Telemetry: planTelemetrySpec()})
	require.NoError(t, err)
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(wire, &raw))
	require.JSONEq(t, `{
		"registry": "telemetry/registry.yaml",
		"ui": {
			"spans": [{"name": "logs.search", "attributes": [
				{"key": "plugin.result_bucket", "type": "enum", "values": ["0", "1", "2-10", "11+"]}]}],
			"metrics": [{"name": "logs.render", "instrument": "histogram", "unit": "ms"}],
			"events": [{"name": "watch.reset"}]
		}
	}`, string(raw["telemetry"]))
}

func TestTelemetryRoundTrip(t *testing.T) {
	minimum, maximum := int64(0), int64(500)
	spec := planTelemetrySpec()
	spec.UI.Spans[0].Attributes = append(spec.UI.Spans[0].Attributes,
		config.UIAttributeSpec{Key: "plugin.lines", Type: config.UIAttributeInt, Min: &minimum, Max: &maximum},
		config.UIAttributeSpec{Key: "plugin.follow", Type: config.UIAttributeBool})
	spec.UI.Metrics = append(spec.UI.Metrics,
		config.UIMetricSpec{Name: "logs.frame", Instrument: config.UIInstrumentHistogram, Unit: "ms",
			Bounds: []float64{0.5, 1, 4, 16}},
		config.UIMetricSpec{Name: "logs.copies", Instrument: config.UIInstrumentCounter, Unit: "{copy}",
			Attributes: []config.UIAttributeSpec{{Key: "plugin.follow", Type: config.UIAttributeBool}}})
	meta := config.PluginMeta{ID: "logs", Capabilities: []string{"ui", "log.v2"}, Telemetry: spec}
	require.NoError(t, meta.Validate())

	for _, codec := range []struct {
		name      string
		marshal   func(any) ([]byte, error)
		unmarshal func([]byte, any) error
	}{
		{"JSON", json.Marshal, json.Unmarshal},
		{"YAML", yaml.Marshal, yaml.Unmarshal},
	} {
		t.Run(codec.name, func(t *testing.T) {
			wire, err := codec.marshal(meta)
			require.NoError(t, err)
			var decoded config.PluginMeta
			require.NoError(t, codec.unmarshal(wire, &decoded))
			require.NoError(t, decoded.Validate())
			require.Equal(t, spec, decoded.Telemetry)
		})
	}
	t.Run("Load", func(t *testing.T) {
		wire, err := yaml.Marshal(meta)
		require.NoError(t, err)
		decoded, err := loadTelemetry(string(wire))
		require.NoError(t, err)
		require.Equal(t, spec, decoded.Telemetry)
	})
}

//nolint:lll // one table row per line
func TestTelemetryAbsent(t *testing.T) {
	for _, manifest := range []string{telemetryHeader, telemetryHeader + "telemetry:\n", telemetryHeader + "telemetry: null\n"} {
		meta, err := loadTelemetry(manifest)
		require.NoError(t, err)
		require.Nil(t, meta.Telemetry)
	}
	var meta config.PluginMeta
	require.NoError(t, json.Unmarshal([]byte(`{"id":"logs","telemetry":null}`), &meta))
	require.Nil(t, meta.Telemetry)
	wire, err := json.Marshal(config.PluginMeta{ID: "logs"})
	require.NoError(t, err)
	require.NotContains(t, string(wire), "telemetry")
}

//nolint:lll // one table row per line
func TestTelemetryValidCases(t *testing.T) {
	for name, manifest := range map[string]string{
		"registry only":       "id: logs\ncapabilities: [resource]\ntelemetry: {registry: telemetry/registry.yml}\n",
		"double extension":    "id: logs\ncapabilities: [resource]\ntelemetry: {registry: telemetry/.yml.yaml}\n",
		"ui only":             "id: logs\ncapabilities: [ui]\ntelemetry: {ui: {events: [{name: opened}]}}\n",
		"six segments":        ui("{spans: [{name: a.b.c.d.e.f}]}"),
		"digit segment":       ui("{spans: [{name: logs.2xx}]}"),
		"plugin later":        ui("{spans: [{name: logs.plugin.omniview}]}"),
		"same name per kind":  ui("{spans: [{name: a}], events: [{name: a}], metrics: [{name: a, instrument: counter}]}"),
		"annotation unit":     ui("{metrics: [{name: a, instrument: counter, unit: '{line_count}'}]}"),
		"int range":           ui("{events: [{name: a, attributes: [{key: plugin.n, type: int, min: -9007199254740991, max: 9007199254740991}]}]}"),
		"single int":          ui("{events: [{name: a, attributes: [{key: plugin.n, type: int, min: 3, max: 3}]}]}"),
		"dotted key":          ui("{events: [{name: a, attributes: [{key: plugin.result.bucket, type: bool}]}]}"),
		"histogram no bounds": ui("{metrics: [{name: a, instrument: histogram}]}"),
	} {
		t.Run(name, func(t *testing.T) {
			meta, err := loadTelemetry(manifest)
			require.NoError(t, err)
			require.NoError(t, meta.Validate())
		})
	}
}

//nolint:lll // one table row per line
func TestTelemetryLimits(t *testing.T) {
	entries := func(n int, format string) string {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = fmt.Sprintf(format, i)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	}
	attributes := func(n int) string { return entries(n, "{key: plugin.a%d, type: bool}") }
	values := func(n int) string { return entries(n, "v%d") }
	bounds := func(n int) string { return entries(n, "%d") }
	for _, tc := range []struct {
		name, ui string
		max      int
	}{
		{"spans", "{spans: %s}", config.MaxUITelemetrySpans},
		{"metrics", "{metrics: %s}", config.MaxUITelemetryMetrics},
		{"events", "{events: %s}", config.MaxUITelemetryEvents},
		{"attributes", "{events: [{name: a, attributes: %s}]}", config.MaxUITelemetryAttributes},
		{"enum values", "{events: [{name: a, attributes: [{key: plugin.a, type: enum, values: %s}]}]}", config.MaxUITelemetryEnumValues},
		{"bounds", "{metrics: [{name: a, instrument: histogram, bounds: %s}]}", config.MaxUITelemetryBounds},
	} {
		list := func(n int) string {
			switch tc.name {
			case "spans", "events":
				return entries(n, "{name: n%d}")
			case "metrics":
				return entries(n, "{name: n%d, instrument: counter}")
			case "attributes":
				return attributes(n)
			case "enum values":
				return values(n)
			default:
				return bounds(n)
			}
		}
		t.Run(tc.name, func(t *testing.T) {
			at := ui("" + fmt.Sprintf(tc.ui, list(tc.max)) + "")
			_, err := loadTelemetry(at)
			require.NoError(t, err)
			over := ui("" + fmt.Sprintf(tc.ui, list(tc.max+1)) + "")
			_, err = loadTelemetry(over)
			require.ErrorIs(t, err, config.ErrInvalidTelemetry)
			require.ErrorContains(t, err, strconv.Itoa(tc.max))
		})
	}
	long := strings.Repeat("a", config.MaxUITelemetryNameLength)
	_, err := loadTelemetry(ui("{events: [{name: " + long + "}]}"))
	require.NoError(t, err)
	_, err = loadTelemetry(ui("{events: [{name: " + long + "a}]}"))
	require.ErrorIs(t, err, config.ErrInvalidTelemetry)
}

//nolint:lll // one table row per line
func TestTelemetryRejections(t *testing.T) {
	event := func(attribute string) string {
		return ui("{events: [{name: a, attributes: [" + attribute + "]}]}")
	}
	metric := func(fields string) string {
		return ui("{metrics: [{name: a, " + fields + "}]}")
	}
	span := func(name string) string {
		return ui("{spans: [{name: '" + name + "'}]}")
	}
	for _, tc := range []struct {
		name, manifest, message string
	}{
		{"empty block", telemetryHeader + "telemetry: {}\n", "telemetry must declare registry or ui"},
		{"empty ui", ui("{}"), "telemetry.ui must declare a span, metric or event"},
		{"empty lists", ui("{spans: [], events: []}"), "must declare a span"},
		{"ui without capability", "id: logs\ncapabilities: [log.v2]\ntelemetry: {ui: {events: [{name: a}]}}\n",
			"telemetry.ui requires the ui capability"},
		{"registry without backend", "id: logs\ncapabilities: [ui]\ntelemetry: {registry: telemetry/registry.yaml}\n",
			"telemetry.registry requires a backend capability"},
		{"dotted plugin id", "id: dev.logs\ncapabilities: [ui]\ntelemetry: {ui: {events: [{name: a}]}}\n",
			`telemetry.ui requires a plugin id of lower-case letters, digits, _ and -`},
		{"absolute registry", telemetryHeader + "telemetry: {registry: /etc/registry.yaml}\n", "must be a .yaml or .yml path"},
		{"escaping registry", telemetryHeader + "telemetry: {registry: ../registry.yaml}\n", "inside the plugin"},
		{"unclean registry", telemetryHeader + "telemetry: {registry: telemetry/./registry.yaml}\n", "inside the plugin"},
		{"backslash registry", telemetryHeader + `telemetry: {registry: 'telemetry\registry.yaml'}` + "\n", "inside the plugin"},
		{"json registry", telemetryHeader + "telemetry: {registry: telemetry/registry.json}\n", ".yaml or .yml"},
		{"bare extension", telemetryHeader + "telemetry: {registry: telemetry/.yaml}\n", ".yaml or .yml"},

		{"empty name", span(""), `invalid name ""`},
		{"plugin prefix", span("plugin.logs.search"), "not with plugin. or omniview."},
		{"bare plugin", span("plugin"), "invalid name"},
		{"omniview prefix", span("omniview.logs"), "not with plugin. or omniview."},
		{"upper case", span("Logs.search"), "invalid name"},
		{"leading digit", span("1logs"), "invalid name"},
		{"hyphen", span("logs-search"), "invalid name"},
		{"empty segment", span("logs..search"), "invalid name"},
		{"trailing dot", span("logs."), "invalid name"},
		{"seven segments", span("a.b.c.d.e.f.g"), "invalid name"},
		{"non-ascii", span("logs.sé"), "invalid name"},
		{"duplicate span", ui("{spans: [{name: a}, {name: a}]}"),
			`telemetry.ui.spans[1]: duplicate span name "a"`},
		{"duplicate event", ui("{events: [{name: a}, {name: a}]}"), "duplicate event name"},
		{"duplicate metric across instruments",
			ui("{metrics: [{name: a, instrument: counter}, {name: a, instrument: histogram}]}"),
			"duplicate metric name"},

		{"key without prefix", event("{key: result_bucket, type: bool}"), `invalid attribute key "result_bucket"`},
		{"omniview key", event("{key: omniview.plugin.id, type: bool}"), "invalid attribute key"},
		{"double prefix", event("{key: plugin.plugin.id, type: bool}"), "invalid attribute key"},
		{"bare prefix", event("{key: plugin., type: bool}"), "invalid attribute key"},
		{"duplicate key", event("{key: plugin.a, type: bool}, {key: plugin.a, type: bool}"), `duplicate attribute "plugin.a"`},
		{"string type", event("{key: plugin.a, type: string}"), "type must be enum, int or bool"},
		{"missing type", event("{key: plugin.a}"), "type must be enum, int or bool"},
		{"enum no values", event("{key: plugin.a, type: enum}"), "an enum needs 1 to 32 values"},
		{"enum empty value", event("{key: plugin.a, type: enum, values: ['']}"), `invalid enum value ""`},
		{"enum upper value", event("{key: plugin.a, type: enum, values: [Big]}"), "invalid enum value"},
		{"enum space value", event("{key: plugin.a, type: enum, values: ['a b']}"), "invalid enum value"},
		{"enum leading dash", event("{key: plugin.a, type: enum, values: ['-1']}"), "invalid enum value"},
		{"enum long value", event("{key: plugin.a, type: enum, values: [" + strings.Repeat("v", 65) + "]}"), "invalid enum value"},
		{"enum duplicate", event("{key: plugin.a, type: enum, values: [x, x]}"), `duplicate enum value "x"`},
		{"enum with range", event("{key: plugin.a, type: enum, values: [x], min: 1}"), "an enum takes no min or max"},
		{"int with values", event("{key: plugin.a, type: int, values: ['1'], min: 0, max: 1}"), "an int takes no values"},
		{"int without max", event("{key: plugin.a, type: int, min: 0}"), "an int needs min and max"},
		{"int reversed", event("{key: plugin.a, type: int, min: 2, max: 1}"), "ordered"},
		{"int unsafe", event("{key: plugin.a, type: int, min: 0, max: 9007199254740992}"), "2^53-1"},
		{"bool with values", event("{key: plugin.a, type: bool, values: ['true']}"), "a bool takes no values"},

		{"no instrument", metric("unit: ms"), `instrument must be counter or histogram, got ""`},
		{"gauge", metric("instrument: gauge"), "instrument must be counter or histogram"},
		{"updown", metric("instrument: updowncounter"), "instrument must be counter or histogram"},
		{"counter bounds", metric("instrument: counter, bounds: [1]"), "bounds are only for a histogram"},
		{"unsorted bounds", metric("instrument: histogram, bounds: [1, 1]"), "strictly increasing"},
		{"infinite bound", metric("instrument: histogram, bounds: [1, .inf]"), "finite"},
		{"nan bound", metric("instrument: histogram, bounds: [.nan]"), "finite"},
		{"unit words", metric("instrument: counter, unit: seconds"), `unit "seconds"`},
		{"unit bytes", metric("instrument: counter, unit: bytes"), "unit"},
		{"unit rate", metric("instrument: counter, unit: By/s"), "unit"},
		{"unit annotation", metric("instrument: counter, unit: '{Lines}'"), "unit"},
		{"unit empty annotation", metric("instrument: counter, unit: '{}'"), "unit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadTelemetry(tc.manifest)
			require.ErrorIs(t, err, config.ErrInvalidTelemetry)
			require.ErrorContains(t, err, tc.message)
		})
	}
}

// Validate runs the same checks on a manifest built in Go or decoded from JSON.
func TestTelemetryValidate(t *testing.T) {
	meta := config.PluginMeta{ID: "logs", Capabilities: []string{"ui"}, Telemetry: &config.TelemetrySpec{
		UI: &config.UITelemetrySpec{Spans: []config.UISpanSpec{{Name: "plugin.logs"}}},
	}}
	require.ErrorIs(t, meta.Validate(), config.ErrInvalidTelemetry)

	var decoded config.PluginMeta
	require.NoError(t, json.Unmarshal([]byte(`{"id":"logs","capabilities":["ui"],
		"telemetry":{"ui":{"events":[{"name":"a","attributes":[{"key":"a","type":"bool"}]}]}}}`), &decoded))
	err := decoded.Validate()
	require.ErrorIs(t, err, config.ErrInvalidTelemetry)
	require.ErrorContains(t, err, `telemetry.ui.events[0] "a": invalid attribute key "a"`)
}

// An id that passes the ident rule but not the telemetry rule is refused with a
// sentence that does not hold it.
func TestTelemetryPluginIDErrorNeverHoldsTheId(t *testing.T) {
	_, err := loadTelemetry("id: dev.logs\ncapabilities: [ui]\ntelemetry: {ui: {events: [{name: a}]}}\n")
	require.ErrorIs(t, err, config.ErrInvalidTelemetry)
	require.NotContains(t, err.Error(), "dev.logs")
}

// Load refuses a plugin id before the telemetry rules run, so the telemetry
// rule on the id is reached by Validate on a manifest decoded from JSON.
func TestTelemetryValidateChecksThePluginIDCharacters(t *testing.T) {
	const block = `"capabilities":["ui"],"telemetry":{"ui":{"events":[{"name":"a"}]}}`
	var underscore, capital config.PluginMeta
	require.NoError(t, json.Unmarshal([]byte(`{"id":"my_plugin-2",`+block+`}`), &underscore))
	require.NoError(t, underscore.Validate())
	require.NoError(t, json.Unmarshal([]byte(`{"id":"Logs",`+block+`}`), &capital))
	err := capital.Validate()
	require.ErrorIs(t, err, config.ErrInvalidTelemetry)
	require.ErrorContains(t, err, "plugin id")
}

//nolint:lll // one table row per line
func TestTelemetryShapeErrors(t *testing.T) {
	for name, manifest := range map[string]string{
		"unknown telemetry field": telemetryHeader + "telemetry: {registy: telemetry/registry.yaml}\n",
		"unknown ui field":        ui("{span: [{name: a}]}"),
		"unknown span field":      ui("{spans: [{name: a, attributes: [], attrs: []}]}"),
		"unknown event field":     ui("{events: [{name: a, kind: x}]}"),
		"unknown metric field":    ui("{metrics: [{name: a, instrument: counter, buckets: [1]}]}"),
		"unknown attribute field": ui("{events: [{name: a, attributes: [{key: plugin.a, type: bool, class: local}]}]}"),
		"telemetry list":          telemetryHeader + "telemetry: [registry]\n",
		"ui scalar":               ui("spans"),
		"span scalar":             ui("{spans: [logs.search]}"),
		"yaml anchor":             telemetryHeader + "telemetry: {ui: {events: [{name: a, attributes: [&k {key: plugin.a, type: bool}]}, {name: b, attributes: [*k]}]}}\n",
		"merge key":               telemetryHeader + "telemetry: {ui: {events: [{<<: {name: a}}]}}\n",
		"float min":               ui("{events: [{name: a, attributes: [{key: plugin.a, type: int, min: 0.5, max: 1}]}]}"),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadTelemetry(manifest)
			require.Error(t, err)
			require.ErrorIs(t, err, config.ErrInvalidTelemetry, "the host drops a block that fails to decode")
		})
	}
	for name, document := range map[string]string{
		"unknown member":    `{"registy":"telemetry/registry.yaml"}`,
		"nested unknown":    `{"ui":{"events":[{"name":"a","kind":"x"}]}}`,
		"repeated member":   `{"registry":"a.yaml","registry":"b.yaml"}`,
		"case folded":       `{"Registry":"telemetry/registry.yaml"}`,
		"nested null":       `{"ui":{"events":null}}`,
		"null attribute":    `{"ui":{"events":[{"name":"a","attributes":[null]}]}}`,
		"string bounds":     `{"ui":{"metrics":[{"name":"a","instrument":"histogram","bounds":"1"}]}}`,
		"string min":        `{"ui":{"events":[{"name":"a","attributes":[{"key":"plugin.a","type":"int","min":"0","max":1}]}]}}`,
		"block not mapping": `["telemetry/registry.yaml"]`,
	} {
		t.Run("JSON "+name, func(t *testing.T) {
			var meta config.PluginMeta
			err := json.Unmarshal([]byte(`{"id":"logs","capabilities":["ui"],"telemetry":`+document+`}`), &meta)
			require.ErrorIs(t, err, config.ErrInvalidTelemetry)
			require.Nil(t, meta.Telemetry)
		})
	}
	t.Run("JSON repeated telemetry member", func(t *testing.T) {
		var meta config.PluginMeta
		err := json.Unmarshal([]byte(`{"id":"logs","capabilities":["ui"],`+
			`"telemetry":{"registry":"a.yaml"},"telemetry":{"registry":"b.yaml"}}`), &meta)
		require.ErrorIs(t, err, config.ErrInvalidTelemetry)
		require.Nil(t, meta.Telemetry)
	})
	t.Run("JSON single null telemetry", func(t *testing.T) {
		var meta config.PluginMeta
		require.NoError(t, json.Unmarshal([]byte(`{"id":"logs","telemetry":null}`), &meta))
		require.Nil(t, meta.Telemetry)
	})
}

// A failed decode leaves the receiver's existing telemetry as it was.
func TestTelemetryDecodeDoesNotWriteThrough(t *testing.T) {
	original := planTelemetrySpec()
	meta := config.PluginMeta{Telemetry: original}
	before := *original.UI
	err := meta.Load(strings.NewReader(ui("{spans: [{name: plugin.bad}]}")))
	require.ErrorIs(t, err, config.ErrInvalidTelemetry)
	require.Same(t, original, meta.Telemetry)
	require.Equal(t, before, *meta.Telemetry.UI)
	require.Equal(t, planTelemetrySpec(), meta.Telemetry)

	err = json.Unmarshal([]byte(`{"telemetry":{"ui":{"spans":[{"name":"x"}]},"bogus":1}}`), &meta)
	require.Error(t, err)
	require.Equal(t, planTelemetrySpec(), meta.Telemetry)
}
