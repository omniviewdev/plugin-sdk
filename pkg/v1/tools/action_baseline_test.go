package tools

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

func BenchmarkActionBaselineToolsSchemaAdmission(b *testing.B) {
	// Match the instance action's reason parameter while using the unary tool scope.
	base := `{"type":"object","properties":{"reason":{"type":"string"}},"required":["reason"]}`
	withProperty := func(schema string) string {
		return `{"type":"object","properties":{"reason":{"type":"string"},"value":` + schema + `},"required":["reason"]}`
	}
	// Budget probes use only supported vocabulary and valid JSON.
	overBytes := `{"type":"object","description":"` + strings.Repeat("x", 1<<20) + `"}`
	overDepth := withProperty(strings.Repeat(`{"type":"array","items":`, 130) + `{"type":"integer"}` + strings.Repeat("}", 130))
	var wide strings.Builder
	wide.WriteString(`{"type":"object","properties":{"reason":{"type":"string"}`)
	for i := range 5200 {
		wide.WriteString(`,"n` + strconv.Itoa(i) + `":{"type":"string"}`)
	}
	wide.WriteString(`},"required":["reason"]}`)
	overExponent := withProperty(`{"type":"number","minimum":1e4097}`)
	overNumberLength := withProperty(`{"type":"number","minimum":1` + strings.Repeat("0", 4096) + `}`)

	for _, fixture := range []struct {
		name   string
		schema string
		reject bool
	}{
		{"Valid", base, false},
		{"ValidClosedMinLength", `{"type":"object","properties":{"reason":{"type":"string","minLength":1}},"required":["reason"],"additionalProperties":false}`, false},
		{"RejectByteBudget", overBytes, true},
		{"RejectDepthBudget", overDepth, true},
		{"RejectNodeBudget", wide.String(), true},
		{"RejectExponentBudget", overExponent, true},
		{"RejectNumberLengthBudget", overNumberLength, true},
		{"RejectLocalReference", localReferenceSchema, true},
	} {
		b.Run(fixture.name, func(b *testing.B) {
			raw := wireToolDescriptor("restart", sdkaction.EffectWrite, fixture.schema, "")
			admit := func() error {
				var descriptor sdkaction.Descriptor
				if err := json.Unmarshal(raw, &descriptor); err != nil {
					return err
				}
				return validateToolLane(&descriptor)
			}
			if err := admit(); (err != nil) != fixture.reject {
				b.Fatalf("tool schema rejection wanted %t, got %v", fixture.reject, err)
			}
			b.ReportAllocs()
			for b.Loop() {
				if err := admit(); (err != nil) != fixture.reject {
					b.Fatalf("unexpected tool schema admission result: %v", err)
				}
			}
			b.ReportMetric(float64(len(fixture.schema)), "schema-B/op")
		})
	}
}
