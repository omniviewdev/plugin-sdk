package action_test

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/stretchr/testify/require"
)

func TestScalarWireGolden(t *testing.T) {
	for _, tc := range []struct {
		name string
		v    action.Scalar
		wire string
	}{
		{"null", action.Scalar{Kind: "null"}, `{"kind":"null"}`},
		{"false", action.Scalar{Kind: "bool"}, `{"kind":"bool","value":false}`},
		{"true", action.Scalar{Kind: "bool", Bool: true}, `{"kind":"bool","value":true}`},
		{"empty string", action.Scalar{Kind: "string"}, `{"kind":"string","value":""}`},
		{"escaped string", action.Scalar{Kind: "string", String: "é<&>\n\"\\\u2028"}, `{"kind":"string","value":"é\u003c\u0026\u003e\n\"\\\u2028"}`},
		{"int minimum", action.Scalar{Kind: "int64", Int: "-9223372036854775808"}, `{"kind":"int64","value":"-9223372036854775808"}`},
		{"int maximum", action.Scalar{Kind: "int64", Int: "9223372036854775807"}, `{"kind":"int64","value":"9223372036854775807"}`},
		{"uint maximum", action.Scalar{Kind: "uint64", Uint: "18446744073709551615"}, `{"kind":"uint64","value":"18446744073709551615"}`},
		{"uint zero", action.Scalar{Kind: "uint64", Uint: "0"}, `{"kind":"uint64","value":"0"}`},
		{"double", action.Scalar{Kind: "double", Double: 1.5}, `{"kind":"double","value":1.5}`},
		{"negative zero", action.Scalar{Kind: "double", Double: math.Copysign(0, -1)}, `{"kind":"double","value":-0}`},
		{"timestamp", action.Scalar{Kind: "timestamp", Timestamp: "2026-01-01T00:00:00.123456789Z"}, `{"kind":"timestamp","value":"2026-01-01T00:00:00.123456789Z"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			encoded, err := json.Marshal(tc.v)
			require.NoError(t, err)
			require.Equal(t, tc.wire, string(encoded))
			var decoded action.Scalar
			require.NoError(t, json.Unmarshal([]byte(tc.wire), &decoded))
			require.Equal(t, tc.v, decoded)
			if tc.v.Kind == "double" {
				require.Equal(t, math.Float64bits(tc.v.Double), math.Float64bits(decoded.Double))
			}
		})
	}
}

func TestScalarTimestampNormalization(t *testing.T) {
	const shifted = `{"kind":"timestamp","value":"2026-01-01T00:30:00.100000000+01:30"}`
	const canonical = `{"kind":"timestamp","value":"2025-12-31T23:00:00.1Z"}`
	var decoded action.Scalar
	require.NoError(t, json.Unmarshal([]byte(shifted), &decoded))
	require.Equal(t, "2025-12-31T23:00:00.1Z", decoded.Timestamp)
	encoded, err := json.Marshal(action.Scalar{Kind: "timestamp", Timestamp: "2026-01-01T00:30:00.100000000+01:30"})
	require.NoError(t, err)
	require.Equal(t, canonical, string(encoded))
}

func TestScalarRejectsMalformedGoValues(t *testing.T) {
	for _, tc := range []struct {
		name string
		v    action.Scalar
	}{
		{"missing kind", action.Scalar{}},
		{"inactive bool", action.Scalar{Kind: "null", Bool: true}},
		{"inactive string", action.Scalar{Kind: "bool", String: "private-marker"}},
		{"inactive int", action.Scalar{Kind: "null", Int: "1"}},
		{"inactive uint", action.Scalar{Kind: "null", Uint: "1"}},
		{"inactive negative zero", action.Scalar{Kind: "string", Double: math.Copysign(0, -1)}},
		{"inactive timestamp", action.Scalar{Kind: "null", Timestamp: "private-marker"}},
		{"invalid UTF-8", action.Scalar{Kind: "string", String: "\xff"}},
		{"non-finite NaN", action.Scalar{Kind: "double", Double: math.NaN()}},
		{"non-finite infinity", action.Scalar{Kind: "double", Double: math.Inf(-1)}},
		{"malformed signed integer", action.Scalar{Kind: "int64", Int: "private-marker"}},
		{"overflow", action.Scalar{Kind: "int64", Int: "9223372036854775808"}},
		{"underflow", action.Scalar{Kind: "int64", Int: "-9223372036854775809"}},
		{"unsigned overflow", action.Scalar{Kind: "uint64", Uint: "18446744073709551616"}},
		{"negative unsigned", action.Scalar{Kind: "uint64", Uint: "-1"}},
		{"signed plus", action.Scalar{Kind: "int64", Int: "+1"}},
		{"leading zero", action.Scalar{Kind: "int64", Int: "01"}},
		{"unsigned leading zero", action.Scalar{Kind: "uint64", Uint: "01"}},
		{"integer negative zero", action.Scalar{Kind: "int64", Int: "-0"}},
		{"negative with leading zero", action.Scalar{Kind: "int64", Int: "-01"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := json.Marshal(tc.v)
			require.Error(t, err)
			require.NotContains(t, err.Error(), "private-marker")
		})
	}
	overBudget := action.Scalar{Kind: "string", String: strings.Repeat("<", (16<<20)/6+1)}
	_, err := json.Marshal(overBudget)
	require.ErrorIs(t, err, action.ErrLimit)
}

func TestScalarRejectsMalformedJSON(t *testing.T) {
	for _, tc := range []struct{ name, raw string }{
		{"not object", `null`},
		{"missing kind", `{"value":true}`},
		{"missing value", `{"kind":"bool"}`},
		{"nullable payload", `{"kind":"string","value":null}`},
		{"null with payload", `{"kind":"null","value":null}`},
		{"unknown member", `{"kind":"null","private-marker":0}`},
		{"wrong kind case", `{"Kind":"bool","value":false}`},
		{"wrong value case", `{"kind":"bool","Value":false}`},
		{"duplicate kind", `{"kind":"bool","kind":"string","value":"x"}`},
		{"duplicate escaped value key", `{"kind":"bool","value":false,"\u0076alue":true}`},
		{"unexpected container", `{"kind":"list","value":[{"kind":"null"}]}`},
		{"unsigned raw number", `{"kind":"uint64","value":18446744073709551615}`},
		{"signed raw number", `{"kind":"int64","value":-9223372036854775808}`},
		{"quoted double", `{"kind":"double","value":"1.0"}`},
		{"overflowing double", `{"kind":"double","value":1e400}`},
		{"bool as text", `{"kind":"bool","value":"private-marker"}`},
		{"bad timestamp zone hour", `{"kind":"timestamp","value":"2026-01-01T00:00:00+24:00"}`},
		{"bad timestamp zone minute", `{"kind":"timestamp","value":"2026-01-01T00:00:00-00:60"}`},
		{"timestamp fraction too long", `{"kind":"timestamp","value":"2026-01-01T00:00:00.1234567890Z"}`},
		{"timestamp comma", `{"kind":"timestamp","value":"2026-01-01T00:00:00,1Z"}`},
		{"timestamp not padded", `{"kind":"timestamp","value":"2026-01-01T1:00:00.1Z"}`},
		{"timestamp no zone", `{"kind":"timestamp","value":"2026-01-01T00:00:00.1"}`},
		{"timestamp before UTC limit", `{"kind":"timestamp","value":"0001-01-01T00:00:00+01:00"}`},
		{"timestamp after UTC limit", `{"kind":"timestamp","value":"9999-12-31T23:59:59-01:00"}`},
		{"malformed UTF-8", "{\"kind\":\"string\",\"value\":\"\xff\"}"},
		{"malformed surrogate", `{"kind":"string","value":"private-marker\uDFFF"}`},
		{"trailing input", `{"kind":"bool","value":false} {}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := action.Scalar{Kind: "int64", Int: "9007199254740993"}
			value := original
			err := json.Unmarshal([]byte(tc.raw), &value)
			require.Error(t, err)
			require.NotContains(t, err.Error(), "private-marker")
			require.Equal(t, original, value)
		})
	}
}
