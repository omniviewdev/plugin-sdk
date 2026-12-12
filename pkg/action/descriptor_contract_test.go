package action_test

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/stretchr/testify/require"
)

func richDescriptor() action.Descriptor {
	return action.Descriptor{
		ID: "drain", Label: "Drain", Description: "Evict workloads.", Icon: "node",
		Scope: action.ScopeInstance, Streaming: true, Effect: action.EffectDestructive,
		ParamsSchema: &action.Schema{
			Properties: map[string]action.SchemaProperty{
				"graceSeconds": {Type: action.SchemaInteger, Minimum: action.Number("0"), Maximum: action.Number("9007199254740993")},
				"mode":         {Type: action.SchemaString, Enum: []string{"safe", "force"}, MinLength: new(uint64(1))},
				"targets": {Type: action.SchemaArray, Items: &action.SchemaProperty{
					Type:                 action.SchemaObject,
					Properties:           map[string]action.SchemaProperty{"uid": {Type: action.SchemaString}},
					Required:             []string{"uid"},
					AdditionalProperties: new(false),
				}},
			},
			Required:             []string{"mode", "targets"},
			Description:          "Draining options.",
			AdditionalProperties: new(false),
		},
		OutputSchema: &action.Schema{
			Properties: map[string]action.SchemaProperty{"completed": {Type: action.SchemaBoolean}},
			Required:   []string{"completed"},
		},
		Hidden: true, Group: "maintenance-2", Order: -7,
		Confirmation: &action.Confirmation{Title: "Drain {name}?", Message: "Workloads will move.", Label: "Drain"},
		Availability: &action.Availability{
			Representation: "document",
			When: []action.Condition{
				{Field: []string{"spec", "paused"}, Op: action.ConditionEquals, Value: &action.Scalar{Kind: "bool"}},
				{Field: []string{"status", "observedGeneration"}, Op: action.ConditionNotEquals, Value: &action.Scalar{Kind: "int64", Int: "9007199254740993"}},
				{Field: []string{"metadata", "uid"}, Op: action.ConditionPresent},
				{Field: []string{"metadata", "deletionTimestamp"}, Op: action.ConditionAbsent},
			},
			Reason: "Not available for this node.",
		},
		Cancellation:    action.CancellationDetach,
		DeadlineSeconds: 21600,
		ProgressSchema: &action.Schema{
			Properties:  map[string]action.SchemaProperty{"accepted": {Type: action.SchemaInteger, Minimum: action.Number("0")}},
			Description: "Eviction progress.",
		},
		Idempotent: true, OpenWorld: true, Keybinding: "Mod+Shift+D", Bulk: true,
		Presentation: &action.Presentation{Primary: true, Palette: new(false), Agent: new(true)},
	}
}

func TestDescriptorWireGolden(t *testing.T) {
	expected := []action.Descriptor{
		{ID: "inspect", Label: "Inspect", Scope: action.ScopePlugin, Effect: action.EffectRead},
		richDescriptor(),
		{
			ID: "lookup", Label: "Lookup", Scope: action.ScopeConnection, Effect: action.EffectRead,
			ParamsSchema:    action.Schema{AdditionalProperties: new(false)}.Ptr(),
			Presentation:    &action.Presentation{Palette: new(true), Agent: new(false)},
			ConnectionOwner: "catalog-owner",
		},
	}
	golden, err := os.ReadFile("testdata/descriptors.json")
	require.NoError(t, err)
	var decoded []action.Descriptor
	require.NoError(t, json.Unmarshal(golden, &decoded))
	require.Equal(t, expected, decoded)
	require.NoError(t, action.ValidateCatalog(decoded))

	encoded, err := json.Marshal(expected)
	require.NoError(t, err)
	// Compare fields and numeric lexemes without relying on JSON object order.
	require.Equal(t, exactJSONValue(t, golden), exactJSONValue(t, encoded))

	digest, err := action.DescriptorDigest(expected[0])
	require.NoError(t, err)
	require.Equal(t, "ca54f460fd0789217e94b07d46ce7fd4a1ccb15bdd568cc19b142ad0f51db839", digest)
}

func exactJSONValue(t *testing.T, data []byte) any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var value any
	require.NoError(t, dec.Decode(&value))
	return value
}

func TestDescriptorJSONSize(t *testing.T) {
	escaped := richDescriptor()
	escaped.Description = "é <&>\n\u2028"
	escaped.Availability.When[0].Value = &action.Scalar{Kind: "string", String: "<\x00\u2029"}
	escaped.ParamsSchema.Description = "Options for \"<name>\""
	escaped.Order = -2147483648

	empty := validDescriptor()
	empty.ParamsSchema = &action.Schema{Properties: map[string]action.SchemaProperty{}, Required: []string{}}
	empty.OutputSchema = &action.Schema{Properties: map[string]action.SchemaProperty{"object": {
		Type: action.SchemaObject, Properties: map[string]action.SchemaProperty{}, Required: []string{},
	}}}
	empty.Presentation = &action.Presentation{}

	for _, d := range []action.Descriptor{validDescriptor(), escaped, empty} {
		raw, err := json.Marshal(d)
		require.NoError(t, err)
		size, err := action.DescriptorJSONSize(d)
		require.NoError(t, err)
		require.Equal(t, len(raw), size)
		var decoded action.Descriptor
		require.NoError(t, json.Unmarshal(raw, &decoded))
		require.Equal(t, d, decoded)
	}

	escaped.Effect = ""
	size, err := action.DescriptorJSONSize(escaped)
	require.Error(t, err)
	require.Zero(t, size)
}

func TestDescriptorDeepSchemaRoundTrip(t *testing.T) {
	property := action.SchemaProperty{Type: action.SchemaString}
	for range 40 {
		property = action.SchemaProperty{
			Type:       action.SchemaObject,
			Properties: map[string]action.SchemaProperty{"field": property},
		}
	}
	d := validDescriptor()
	d.ParamsSchema = &action.Schema{Properties: map[string]action.SchemaProperty{"nested": property}}
	require.NoError(t, action.Validate(d))
	raw, err := json.Marshal(d)
	require.NoError(t, err)
	var decoded action.Descriptor
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.Equal(t, d, decoded)
}

func TestDescriptorDecodeRefusals(t *testing.T) {
	with := func(member string) string {
		return `{"id":"a","scope":"instance","streaming":true,"effect":"read",` + member + `}`
	}
	availability := func(condition string) string {
		return with(`"availability":{"representation":"r","reason":"Unavailable.","when":[` + condition + `]}`)
	}
	for _, tc := range []struct{ name, raw string }{
		{"v0.34 descriptor", `{"id":"restart","label":"Restart","description":"d","icon":"i","scope":"instance","streaming":true,"paramsSchema":{"type":"object"},"outputSchema":{"type":"object"},"dangerous":true}`},
		{"v0.36 descriptor", `{"id":"restart","scope":"instance","streaming":true,"dangerous":true,"confirmation":{"title":"Restart?","label":"Restart"}}`},
		{"legacy dangerous even with effect", with(`"dangerous":false`)},
		{"legacy schema without root type", with(`"paramsSchema":{"properties":{"x":{"type":"string"}}}`)},
		{"null top level", `null`},
		{"array top level", `[]`},
		{"missing ID", `{"scope":"instance","streaming":true,"effect":"read"}`},
		{"missing scope", `{"id":"a","streaming":true,"effect":"read"}`},
		{"missing streaming", `{"id":"a","scope":"instance","effect":"read"}`},
		{"missing effect", `{"id":"a","scope":"instance","streaming":false}`},
		{"empty effect", `{"id":"a","scope":"instance","streaming":false,"effect":""}`},
		{"null effect", `{"id":"a","scope":"instance","streaming":false,"effect":null}`},
		{"unknown effect", `{"id":"a","scope":"instance","streaming":false,"effect":"private-marker"}`},
		{"title case", with(`"Label":"private-marker"`)},
		{"unknown member", with(`"private-marker":"red"`)},
		{"leaf type", with(`"hidden":"private-marker"`)},
		{"null label", with(`"label":null`)},
		{"null flag", with(`"hidden":null`)},
		{"null order", with(`"order":null`)},
		{"null params schema", with(`"paramsSchema":null`)},
		{"null output schema", with(`"outputSchema":null`)},
		{"null progress schema", with(`"progressSchema":null`)},
		{"null presentation", with(`"presentation":null`)},
		{"null availability", with(`"availability":null`)},
		{"null confirmation", with(`"confirmation":null`)},
		{"null cancellation", with(`"cancellation":null`)},
		{"null connection owner", with(`"connectionOwner":null`)},
		{"duplicate root", with(`"group":"a","group":"b"`)},
		{"duplicate escaped key", with(`"group":"a","gr\u006fup":"b"`)},
		{"case variant in confirmation", with(`"confirmation":{"Title":"T","label":"L"}`)},
		{"unknown confirmation member", with(`"confirmation":{"title":"T","label":"L","private-marker":"red"}`)},
		{"duplicate confirmation member", with(`"confirmation":{"title":"T","label":"L","label":"x"}`)},
		{"null confirmation member", with(`"confirmation":{"title":"T","label":"L","message":null}`)},
		{"shape of confirmation", with(`"confirmation":["private-marker"]`)},
		{"case variant in presentation", with(`"presentation":{"Agent":false}`)},
		{"unknown presentation member", with(`"presentation":{"private-marker":false}`)},
		{"duplicate presentation member", with(`"presentation":{"agent":true,"agent":false}`)},
		{"nullable presentation flag", with(`"presentation":{"agent":null}`)},
		{"numeric presentation flag", with(`"presentation":{"palette":0}`)},
		{"null condition order", with(`"availability":{"representation":"r","reason":"Unavailable.","when":null}`)},
		{"unknown availability field", with(`"availability":{"representation":"r","reason":"Unavailable.","when":[{"field":["x"],"op":"present"}],"private-marker":false}`)},
		{"duplicate availability field", with(`"availability":{"representation":"r","reason":"Unavailable.","reason":"private-marker","when":[{"field":["x"],"op":"present"}]}`)},
		{"null condition", availability(`null`)},
		{"null field key", availability(`{"field":["x",null],"op":"present"}`)},
		{"case variant in condition", availability(`{"Field":["x"],"op":"present"}`)},
		{"unknown condition member", availability(`{"field":["x"],"op":"present","private-marker":false}`)},
		{"duplicate condition member", availability(`{"field":["x"],"op":"present","op":"absent"}`)},
		{"null condition scalar", availability(`{"field":["x"],"op":"equals","value":null}`)},
		{"scalar on presence operator", availability(`{"field":["x"],"op":"present","value":{"kind":"null"}}`)},
		{"duplicate scalar member", availability(`{"field":["x"],"op":"equals","value":{"kind":"bool","value":false,"value":true}}`)},
		{"condition container", availability(`{"field":["x"],"op":"equals","value":{"kind":"map","value":{"x":{"kind":"null"}}}}`)},
		{"condition timestamp", availability(`{"field":["x"],"op":"equals","value":{"kind":"timestamp","value":"2026-01-01T00:00:00Z"}}`)},
		{"invalid schema member", with(`"outputSchema":{"type":"object","properties":{"x":{"type":"string","format":"private-marker"}}}`)},
		{"duplicate schema member", with(`"paramsSchema":{"type":"object","properties":{"x":{"type":"string","type":"boolean"}}}`)},
		{"detach finite", `{"id":"a","scope":"instance","streaming":false,"effect":"write","cancellation":"detach"}`},
		{"destructive without message", `{"id":"a","scope":"instance","streaming":true,"effect":"destructive","confirmation":{"title":"T","label":"L"}}`},
		{"hidden destructive without confirmation", `{"id":"a","scope":"instance","streaming":false,"effect":"destructive","hidden":true}`},
		{"streaming local presentation", `{"id":"a","scope":"instance","streaming":true,"effect":"open-ui"}`},
		{"bulk outside instance", `{"id":"a","scope":"plugin","streaming":true,"effect":"read","bulk":true}`},
		{"reserved chord", with(`"keybinding":"Mod+K"`)},
		{"deadline exceeds limit", with(`"deadlineSeconds":21601`)},
		{"negative deadline", with(`"deadlineSeconds":-1`)},
		{"invalid UTF-8", with("\"label\":\"\xff\"")},
		{"unpaired surrogate", with(`"description":"private-marker\uD800"`)},
		{"trailing JSON", with(`"group":"g"`) + ` {}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := validDescriptor()
			d := original
			err := json.Unmarshal([]byte(tc.raw), &d)
			require.Error(t, err)
			require.NotContains(t, err.Error(), "private-marker")
			require.Equal(t, original, d)
		})
	}
}

func TestDescriptorDigest(t *testing.T) {
	d := validDescriptor()
	d.ParamsSchema = &action.Schema{Properties: map[string]action.SchemaProperty{
		"reason": {Type: action.SchemaString}, "extra": {Type: action.SchemaBoolean},
	}}
	d.Presentation = &action.Presentation{}
	original, err := action.DescriptorDigest(d)
	require.NoError(t, err)
	require.Regexp(t, `^[0-9a-f]{64}$`, original)

	var decoded action.Descriptor
	require.NoError(t, json.Unmarshal([]byte(`{
		"effect":"write", "paramsSchema":{"properties":{"reason":{"type":"string"},"extra":{"type":"boolean"}},"type":"object"},
		"presentation":{}, "streaming":true, "scope":"instance", "label":"Restart", "\u0069d":"restart"
	}`), &decoded))
	for _, same := range []action.Descriptor{d.Clone(), decoded} {
		digest, err := action.DescriptorDigest(same)
		require.NoError(t, err)
		require.Equal(t, original, digest)
	}

	seen := map[string]string{original: "base"}
	for _, tc := range []struct {
		name   string
		mutate func(*action.Descriptor)
	}{
		{"id", func(d *action.Descriptor) { d.ID = "different" }},
		{"label", func(d *action.Descriptor) { d.Label = "Other" }},
		{"description", func(d *action.Descriptor) { d.Description = "Changes target." }},
		{"icon", func(d *action.Descriptor) { d.Icon = "run" }},
		{"scope", func(d *action.Descriptor) { d.Scope = action.ScopeType }},
		{"streaming", func(d *action.Descriptor) { d.Streaming = false }},
		{"effect", func(d *action.Descriptor) { d.Effect = action.EffectRead }},
		{"params", func(d *action.Descriptor) { d.ParamsSchema.Required = []string{"reason"} }},
		{"output", func(d *action.Descriptor) { d.OutputSchema = action.Schema{}.Ptr() }},
		{"hidden", func(d *action.Descriptor) { d.Hidden = true }},
		{"group", func(d *action.Descriptor) { d.Group = "maintenance" }},
		{"order", func(d *action.Descriptor) { d.Order = 2 }},
		{"confirmation", func(d *action.Descriptor) { d.Confirmation = confirmationFixture() }},
		{"availability", func(d *action.Descriptor) { d.Availability = availabilityFixture() }},
		{"cancellation", func(d *action.Descriptor) { d.Cancellation = action.CancellationStop }},
		{"deadline", func(d *action.Descriptor) { d.DeadlineSeconds = 600 }},
		{"progress", func(d *action.Descriptor) { d.ProgressSchema = action.Schema{}.Ptr() }},
		{"idempotent", func(d *action.Descriptor) { d.Idempotent = true }},
		{"open world", func(d *action.Descriptor) { d.OpenWorld = true }},
		{"keybinding", func(d *action.Descriptor) { d.Keybinding = "Mod+Shift+G" }},
		{"presentation", func(d *action.Descriptor) { d.Presentation = nil }},
		{"primary", func(d *action.Descriptor) { d.Presentation.Primary = true }},
		{"explicit agent false", func(d *action.Descriptor) { d.Presentation.Agent = new(false) }},
		{"explicit palette false", func(d *action.Descriptor) { d.Presentation.Palette = new(false) }},
		{"bulk", func(d *action.Descriptor) { d.Bulk = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := d.Clone()
			tc.mutate(&changed)
			digest, err := action.DescriptorDigest(changed)
			require.NoError(t, err)
			if prior, exists := seen[digest]; exists {
				t.Fatalf("digest does not distinguish %s from %s", tc.name, prior)
			}
			seen[digest] = tc.name
		})
	}

	d.Scope = action.ScopeConnection
	owned, err := action.DescriptorDigest(d)
	require.NoError(t, err)
	d.ConnectionOwner = "catalog-owner"
	delegated, err := action.DescriptorDigest(d)
	require.NoError(t, err)
	require.NotEqual(t, owned, delegated)

	d.Effect = ""
	invalid, err := action.DescriptorDigest(d)
	require.Error(t, err)
	require.Empty(t, invalid)
	d.Effect = action.EffectDestructive
	invalid, err = action.DescriptorDigest(d)
	require.Error(t, err, "digest must not admit unconfirmed destructive actions")
	require.Empty(t, invalid)
}

func TestDescriptorCloneOwnsMutableMembers(t *testing.T) {
	d := richDescriptor()
	before, err := json.Marshal(d)
	require.NoError(t, err)
	clone := d.Clone()
	require.Equal(t, d, clone)

	*clone.ParamsSchema.AdditionalProperties = true
	clone.ParamsSchema.Required[0] = "unknown"
	mode := clone.ParamsSchema.Properties["mode"]
	mode.Enum[0] = "other"
	*mode.MinLength = 9
	*clone.ParamsSchema.Properties["graceSeconds"].Maximum = "1"
	clone.ParamsSchema.Properties["targets"].Items.Required[0] = "different"
	clone.OutputSchema.Properties["completed"] = action.SchemaProperty{Type: action.SchemaString}
	*clone.ProgressSchema.Properties["accepted"].Minimum = "3"
	clone.Confirmation.Title = "Different confirmation"
	clone.Availability.Reason = "Different reason"
	clone.Availability.When[0].Field[0] = "different"
	clone.Availability.When[0].Op = action.ConditionNotEquals
	clone.Availability.When[0].Value.Bool = true
	clone.Presentation.Primary = false
	*clone.Presentation.Palette = true
	*clone.Presentation.Agent = false

	after, err := json.Marshal(d)
	require.NoError(t, err)
	require.Equal(t, before, after, "mutating a clone changed the pinned original")
}
