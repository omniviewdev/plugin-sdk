package action

import (
	"errors"
	"strconv"
	"strings"
	"testing"
)

func TestValidateJSONRejectsMalformedNestedValues(t *testing.T) {
	for name, raw := range map[string]string{
		"duplicate decoded names": `{"list":[{"sensitive":1,"\u0073ensitive":2}]}`,
		"trailing value":          `{"sensitive":1} []`,
		"trailing comma":          `{"sensitive":1,}`,
		"unfinished array":        `{"sensitive":[1`,
		"unterminated string":     `{"sensitive":"abc\`,
		"unpaired high surrogate": `{"sensitive":["\ud800\u0061"]}`,
		"unpaired low surrogate":  `{"\udc00":"sensitive"}`,
		"leading zero":            `{"sensitive":01}`,
		"nonfinite number":        `{"sensitive":NaN}`,
		"malformed UTF-8":         "{\"sensitive\":\"\xff\"}",
	} {
		t.Run(name, func(t *testing.T) {
			err := ValidateJSON([]byte(raw))
			if err == nil || strings.Contains(err.Error(), "sensitive") || errors.Is(err, ErrLimit) {
				t.Fatalf("wanted redacted malformed JSON error, got %v", err)
			}
		})
	}
	for _, raw := range []string{
		`{"\ud83d\ude00":"\ud83d\ude00","literal":"\\ud800","replacement":"\ufffd"}`,
		`[[],{},null,-0,1.5e-1,true,false]`,
		"  null\t",
	} {
		if err := ValidateJSON([]byte(raw)); err != nil {
			t.Fatalf("valid JSON rejected: %v", err)
		}
	}
}

func TestValidateJSONBudgetEdges(t *testing.T) {
	byteEdge := `{}` + strings.Repeat(" ", toolJSONLimits.bytes-2)
	nest := func(depth int) string {
		return strings.Repeat("[", depth-1) + "null" + strings.Repeat("]", depth-1)
	}
	numberEdge := "1" + strings.Repeat("0", maxExactNumberLength-1)
	expEdge := strconv.Itoa(maxExactExponent)
	expBeyond := strconv.Itoa(maxExactExponent + 1)
	for _, tc := range []struct{ name, within, over, reason string }{
		{"bytes", byteEdge, byteEdge + " ", "byte budget"},
		{"depth", nest(toolJSONDepth), nest(toolJSONDepth + 1), "structural budget"},
		{"nodes", schemaTestNullArray(toolJSONLimits.nodes - 1), schemaTestNullArray(toolJSONLimits.nodes), "structural budget"},
		{"numeric token", numberEdge, numberEdge + "0", "number exceeds exact arithmetic budget"},
		{"positive exponent", "1e+" + expEdge, "1e+" + expBeyond, "exponent exceeds exact arithmetic budget"},
		{"negative exponent", "1e-" + expEdge, "1e-" + expBeyond, "exponent exceeds exact arithmetic budget"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateJSON([]byte(tc.within)); err != nil {
				t.Fatalf("budget edge rejected: %v", err)
			}
			if err := ValidateJSON([]byte(tc.over)); !errors.Is(err, ErrLimit) || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("wanted %s, got %v", tc.reason, err)
			}
		})
	}
}

func schemaTestNullArray(n int) string {
	return `[` + strings.Repeat("null,", n-1) + `null]`
}
