package resourcev2

import (
	"encoding/json"
	"strings"
	"testing"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/stretchr/testify/require"
)

func TestActionExpectedDescriptorTransport(t *testing.T) {
	request := instanceActionRequest("")
	request.Input = Value{Kind: "map", Map: map[string]Value{"n": {Kind: "int64", Int: "9007199254740993"}}}
	off := false
	request.ExpectedDescriptor = &sdkaction.Descriptor{
		ID: "run", Label: "Run", Description: "Run the operation.", Icon: "play",
		Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectWrite,
		Presentation: &sdkaction.Presentation{Palette: &off, Agent: &off},
		ParamsSchema: &sdkaction.Schema{
			Properties: map[string]sdkaction.SchemaProperty{
				"n": {Type: sdkaction.SchemaInteger, Minimum: sdkaction.Number("9007199254740993")},
			},
			Required: []string{"n"}, AdditionalProperties: &off,
		},
		Availability: &sdkaction.Availability{
			Representation: "native", Reason: "No replicas.",
			When: []sdkaction.Condition{{
				Field: []string{"spec", "replicas"}, Op: sdkaction.ConditionNotEquals,
				Value: &sdkaction.Scalar{Kind: "uint64", Uint: "0"},
			}},
		},
	}
	wire, err := ToProtoActionRequest(request)
	require.NoError(t, err)
	const descriptorJSON = `{
		"id":"run","label":"Run","description":"Run the operation.","icon":"play",
		"scope":"instance","effect":"write","streaming":false,
		"presentation":{"palette":false,"agent":false},
		"paramsSchema":{"type":"object","properties":{"n":{"type":"integer","minimum":9007199254740993}},"required":["n"],"additionalProperties":false},
		"availability":{"representation":"native","reason":"No replicas.","when":[{"field":["spec","replicas"],"op":"notEquals","value":{"kind":"uint64","value":"0"}}]}
	}`
	require.JSONEq(t, descriptorJSON, string(wire.ExpectedDescriptorJson))
	decoded, err := FromProtoActionRequest(wire)
	require.NoError(t, err)
	require.Equal(t, request.ExpectedDescriptor, decoded.ExpectedDescriptor)

	rawJSON, err := json.Marshal(request)
	require.NoError(t, err)
	var jsonDecoded ActionRequest
	require.NoError(t, json.Unmarshal(rawJSON, &jsonDecoded))
	require.Equal(t, request.ExpectedDescriptor, jsonDecoded.ExpectedDescriptor)
}

func TestActionRequestBudgetIncludesExpectedDescriptorScalars(t *testing.T) {
	const mib = 1 << 20
	input := strings.Repeat("a", 13*mib)
	for _, tc := range []struct {
		name  string
		value string
	}{
		{"plain strings", input[:10*mib]},
		{"escaped JSON strings", strings.Repeat("<", 10*mib/6)}, // '<' encodes as six bytes in descriptor JSON.
	} {
		t.Run(tc.name, func(t *testing.T) {
			scalar := &sdkaction.Scalar{Kind: "string", String: tc.value}
			request := instanceActionRequest("")
			request.ExpectedDescriptor = &sdkaction.Descriptor{
				ID: request.Action, Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectRead,
				Availability: &sdkaction.Availability{
					Representation: "native", Reason: "Target does not match.",
					When: []sdkaction.Condition{
						{Field: []string{"left"}, Op: sdkaction.ConditionEquals, Value: scalar},
						{Field: []string{"right"}, Op: sdkaction.ConditionEquals, Value: scalar},
					},
				},
			}
			request.Input = Value{Kind: "string", String: input[:11*mib]}
			require.NoError(t, ValidateActionRequest(request))

			request.Input.String = input
			require.Equal(t, "RESOURCE_LIMIT", ErrorCode(ValidateActionRequest(request)))
		})
	}
}

func TestActionExpectedDescriptorDecodersRejectLegacyAndMalformedJSON(t *testing.T) {
	request := typeActionRequest()
	wire, err := ToProtoActionRequest(request)
	require.NoError(t, err)
	wire.ExpectedDescriptorJson = []byte{}
	_, err = FromProtoActionRequest(wire)
	require.Equal(t, "INVALID_REQUEST", ErrorCode(err))

	encoded, err := json.Marshal(request)
	require.NoError(t, err)
	var object map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(encoded, &object))
	const fields = `"id":"run","scope":"type","streaming":false`
	const current = fields + `,"effect":"read"`
	for name, raw := range map[string]string{
		"null":                 `null`,
		"empty descriptor":     `{}`,
		"missing effect":       `{` + fields + `}`,
		"legacy dangerous":     `{` + current + `,"dangerous":false}`,
		"duplicate ID":         `{` + current + `,"id":"other"}`,
		"unknown member":       `{` + current + `,"unknown":true}`,
		"null schema":          `{` + current + `,"paramsSchema":null}`,
		"implicit object root": `{` + current + `,"paramsSchema":{"properties":{}}}`,
		"nested duplicate":     `{` + current + `,"paramsSchema":{"type":"object","properties":{"n":{"type":"integer","minimum":1,"minimum":2}}}}`,
		"unsupported keyword":  `{` + current + `,"paramsSchema":{"type":"object","properties":{"n":{"type":"integer","examples":1}}}}`,
		"tools ownership":      `{` + current + `,"connectionOwner":"resource"}`,
	} {
		t.Run(name, func(t *testing.T) {
			wire.ExpectedDescriptorJson = []byte(raw)
			_, err := FromProtoActionRequest(wire)
			require.Equal(t, "INVALID_REQUEST", ErrorCode(err))

			object["expectedDescriptor"] = json.RawMessage(raw)
			requestJSON, err := json.Marshal(object)
			require.NoError(t, err)
			var decoded ActionRequest
			require.Error(t, json.Unmarshal(requestJSON, &decoded))
		})
	}
}
