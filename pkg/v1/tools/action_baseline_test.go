package tools

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

func actionBaselineExpansionSchema(b *testing.B, base json.RawMessage) json.RawMessage {
	b.Helper()
	// Ten doubling levels exceed the schema expansion budget while keeping
	// the source document small. Keep the shared reason constraint alongside them.
	var members map[string]json.RawMessage
	if err := json.Unmarshal(doublingSchema(10), &members); err != nil {
		b.Fatal(err)
	}
	if err := json.Unmarshal(base, &members); err != nil {
		b.Fatal(err)
	}
	raw, err := json.Marshal(members)
	if err != nil {
		b.Fatal(err)
	}
	return raw
}

func BenchmarkActionBaselineToolsSchemaAdmission(b *testing.B) {
	// Match the instance action's input schema. Tool scopes do not describe
	// individual resource instances; only the schema is shared here.
	withMembers := func(extra string) json.RawMessage {
		return json.RawMessage(`{"type":"object","properties":{"reason":{"type":"string"}},"required":["reason"]` + extra + `}`)
	}
	base := withMembers("")

	// These documents cross one decoder budget each without breaking JSON syntax.
	overBytes := make(json.RawMessage, (1<<20)+1)
	copy(overBytes, base)
	for i := len(base); i < len(overBytes); i++ {
		overBytes[i] = ' '
	}
	// Root, 127 nested arrays, then null put the leaf at depth 129.
	overDepth := withMembers(`,"examples":` + strings.Repeat("[", 127) + "null" + strings.Repeat("]", 127))
	// Base has seven nodes; examples adds one array and 9,993 leaves.
	overNodes := withMembers(`,"examples":[` + strings.Repeat("null,", 9992) + `null]`)
	overExponent := withMembers(`,"examples":[1e` + strconv.Itoa(maxExactExponent+1) + `]`)
	overNumberLength := withMembers(`,"examples":[1` + strings.Repeat("0", maxExactNumberLength) + `]`)

	for _, fixture := range []struct {
		name   string
		schema json.RawMessage
		reject string
	}{
		{"Valid", base, ""},
		{"ValidClosedMinLength", json.RawMessage(`{"type":"object","properties":{"reason":{"type":"string","minLength":1}},"required":["reason"],"additionalProperties":false}`), ""},
		{"RejectByteBudget", overBytes, "JSON exceeds byte budget"},
		{"RejectDepthBudget", overDepth, "JSON exceeds structural budget"},
		{"RejectNodeBudget", overNodes, "JSON exceeds structural budget"},
		{"RejectExponentBudget", overExponent, "JSON exponent exceeds exact arithmetic budget"},
		{"RejectNumberLengthBudget", overNumberLength, "JSON number exceeds exact arithmetic budget"},
		{"RejectReferenceExpansionBudget", actionBaselineExpansionSchema(b, base), "schema reference expansion exceeds work budget"},
	} {
		b.Run(fixture.name, func(b *testing.B) {
			descriptor := Descriptor{Name: "restart", Title: "Restart", Scope: ScopePlugin, InputSchema: fixture.schema}
			wantRejection := fixture.reject != ""
			if err := ValidateDescriptor(descriptor); (err != nil) != wantRejection ||
				(wantRejection && !strings.Contains(err.Error(), "input schema: "+fixture.reject)) {
				b.Fatalf("want rejection %q, got %v", fixture.reject, err)
			}
			b.ReportAllocs()
			for b.Loop() {
				if err := ValidateDescriptor(descriptor); (err != nil) != wantRejection {
					b.Fatalf("unexpected tools schema admission result: %v", err)
				}
			}
			b.ReportMetric(float64(len(fixture.schema)), "schema-B/op")
		})
	}
}
