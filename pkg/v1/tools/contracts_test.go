package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	logging "github.com/omniviewdev/plugin-sdk/log"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	toolspb "github.com/omniviewdev/plugin-sdk/proto/v1/tools"
)

func wireToolDescriptor(id string, effect sdkaction.Effect, schema, extraFields string) []byte {
	return fmt.Appendf(nil, `{"id":%q,"label":%q,"scope":"plugin","streaming":false,"effect":%q,"paramsSchema":%s%s}`,
		id, id, effect, schema, extraFields)
}

const localReferenceSchema = `{"type":"object","$defs":{"n":{"type":"integer","minimum":9007199254740993,"maximum":9007199254740993}},"properties":{"n":{"$ref":"#/$defs/n"}},"required":["n"]}`

func TestClientRejectsLegacyAndMalformedSchemasBeforeDispatch(t *testing.T) {
	cases := []struct{ name, schema string }{
		{"malformed", `{`},
		{"missing root type", `{}`},
		{"nonobject root", `{"type":"array"}`},
		{"string root", `{"type":"string"}`},
		{"boolean schema", `true`},
		{"malformed required", `{"type":"object","required":"x"}`},
		{"duplicate required", `{"type":"object","required":["x","x"]}`},
		{"string bound", `{"type":"object","properties":{"x":{"type":"integer","minimum":"1"}}}`},
		{"duplicate nested type", `{"type":"object","properties":{"x":{"type":"integer","type":"string"}}}`},
		{"remote reference", `{"type":"object","$ref":"https://example.com/schema"}`},
		{"local reference", localReferenceSchema},
		{"reference composition", `{"type":"object","$defs":{"s0":false,"s1":{"allOf":[{"$ref":"#/$defs/s0"},{"$ref":"#/$defs/s0"}]}},"allOf":[{"$ref":"#/$defs/s1"}]}`},
		{"cyclic reference", `{"type":"object","$defs":{"loop":{"$ref":"#/$defs/loop"}},"properties":{"child":{"$ref":"#/$defs/loop"}}}`},
		{"anchor reference", `{"type":"object","$defs":{"n":{"$anchor":"number","type":"integer"}},"properties":{"n":{"$ref":"#number"}}}`},
		{"dynamic reference", `{"type":"object","$dynamicAnchor":"node","properties":{"child":{"$dynamicRef":"#node"}}}`},
		{"recursive reference", `{"type":"object","$recursiveRef":"#"}`},
		{"recursive anchor", `{"type":"object","$defs":{"x":{"$recursiveAnchor":true}}}`},
		{"legacy definitions", `{"type":"object","definitions":{"hidden":{"$schema":"http://json-schema.org/draft-07/schema#","dependencies":{"x":{"$ref":"#"}}}}}`},
		{"legacy additional items", `{"type":"object","additionalItems":{"$recursiveRef":"#"}}`},
		{"legacy tuple", `{"type":"object","properties":{"list":{"type":"array","items":[{"$recursiveRef":"#"}]}}}`},
		{"legacy dependencies", `{"type":"object","dependencies":{"x":{"$ref":"#"}}}`},
		{"remote dependency", `{"type":"object","dependencies":{"x":{"$ref":"https://example.com/remote"}}}`},
		{"nested dependencies", `{"type":"object","properties":{"x":{"type":"object","dependencies":{"y":{"$dynamicRef":"#node"}}}}}`},
		{"dependent schemas", `{"type":"object","dependentSchemas":{"x":{"required":["y"]}}}`},
		{"composition", `{"type":"object","allOf":[{"required":["x"]},{"required":["y"]}]}`},
		{"dialect switch", `{"type":"object","$schema":"http://json-schema.org/draft-07/schema#"}`},
		{"unknown format", `{"type":"object","properties":{"x":{"type":"string","format":"unknown"}}}`},
		{"known format", `{"type":"object","properties":{"x":{"type":"string","format":"date-time"}}}`},
		{"unique items", `{"type":"object","properties":{"items":{"type":"array","uniqueItems":true,"items":{"type":"integer"}}}}`},
		{"default", `{"type":"object","properties":{"x":{"type":"string","default":"x"}}}`},
		{"const", `{"type":"object","const":{"dependencies":{},"minLength":18446744073709551616}}`},
		{"nested const", `{"type":"object","properties":{"n":{"type":"integer","const":9007199254740993}}}`},
		{"max length", `{"type":"object","properties":{"value":{"type":"string","maxLength":3}}}`},
		{"min items", `{"type":"object","properties":{"value":{"type":"array","minItems":1}}}`},
		{"max items", `{"type":"object","properties":{"value":{"type":"array","maxItems":1}}}`},
		{"min properties", `{"type":"object","minProperties":18446744073709551616}`},
		{"max properties", `{"type":"object","maxProperties":1}`},
		{"min contains", `{"type":"object","properties":{"value":{"type":"array","minContains":1}}}`},
		{"max contains", `{"type":"object","properties":{"value":{"type":"array","maxContains":1}}}`},
		{"extreme exponent", `{"type":"object","properties":{"x":{"type":"number","minimum":1e1000001}}}`},
	}
	for _, n := range []string{"18446744073709551616", "9223372036854775808", "1e100", "-1", "0.5"} {
		cases = append(cases, struct{ name, schema string }{
			"invalid minLength " + n,
			`{"type":"object","properties":{"value":{"type":"string","minLength":` + n + `}}}`,
		})
	}
	descriptor := validTool("checked", sdkaction.ScopePlugin, sdkaction.EffectRead).Descriptor
	input := toolCall(t, descriptor, `{}`)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, output := range []bool{false, true} {
				raw := wireToolDescriptor(descriptor.ID, descriptor.Effect, tc.schema, "")
				if output {
					raw = wireToolDescriptor(descriptor.ID, descriptor.Effect, `{"type":"object"}`, `,"outputSchema":`+tc.schema)
				}
				peer := &toolsPeer{catalog: &toolspb.ListToolsResponse{
					ContractVersion: ContractVersion,
					DescriptorsJson: [][]byte{raw},
				}}
				_, err := (&PluginClient{client: peer}).CallTool(nil, input)
				require.Equal(t, codes.Internal, status.Code(err))
				require.Zero(t, peer.calls)
			}
		})
	}
}

func TestClientRejectsLegacyAndMalformedDescriptorsBeforeDispatch(t *testing.T) {
	descriptor := validTool("checked", sdkaction.ScopePlugin, sdkaction.EffectRead).Descriptor
	input := toolCall(t, descriptor, `{}`)
	for _, tc := range []struct{ name, raw string }{
		{"old descriptor", `{"name":"checked","title":"Old","scope":"plugin","inputSchema":{"type":"object"},"annotations":{"readOnly":true}}`},
		{"missing effect", `{"id":"checked","scope":"plugin","streaming":false,"paramsSchema":{"type":"object"}}`},
		{"legacy danger", `{"id":"checked","scope":"plugin","streaming":false,"effect":"read","dangerous":false,"paramsSchema":{"type":"object"}}`},
		{"missing schema", `{"id":"checked","scope":"plugin","streaming":false,"effect":"read"}`},
		{"duplicate effect", `{"id":"checked","scope":"plugin","streaming":false,"effect":"read","effect":"write","paramsSchema":{"type":"object"}}`},
		{"legacy annotations", `{"id":"checked","scope":"plugin","streaming":false,"effect":"read","paramsSchema":{"type":"object"},"annotations":{"readOnly":true}}`},
		{"nested unknown", `{"id":"checked","scope":"plugin","streaming":false,"effect":"read","paramsSchema":{"type":"object"},"presentation":{"agent":false,"unsupported":true}}`},
		{"wrong scope", `{"id":"checked","scope":"instance","streaming":false,"effect":"read","paramsSchema":{"type":"object"}}`},
		{"bad ID", `{"id":"Checked","scope":"plugin","streaming":false,"effect":"read","paramsSchema":{"type":"object"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			peer := &toolsPeer{catalog: &toolspb.ListToolsResponse{
				ContractVersion: ContractVersion,
				DescriptorsJson: [][]byte{[]byte(tc.raw)},
			}}
			_, dispatched, err := (&PluginClient{client: peer}).CallToolWithDispatch(nil, input)
			require.Equal(t, codes.Internal, status.Code(err))
			require.False(t, dispatched)
			require.Zero(t, peer.calls)
		})
	}
}

func TestValidationPrecedesHandlerAndFencesBadOutputs(t *testing.T) {
	calls := 0
	tool := validTool("checked", sdkaction.ScopePlugin, sdkaction.EffectRead)
	tool.ParamsSchema = sdkaction.Schema{
		Properties:           map[string]sdkaction.SchemaProperty{"n": {Type: sdkaction.SchemaInteger}},
		Required:             []string{"n"},
		AdditionalProperties: new(false),
	}.Ptr()
	tool.OutputSchema = sdkaction.Schema{
		Properties: map[string]sdkaction.SchemaProperty{"status": {Type: sdkaction.SchemaString, Enum: []string{"ok"}}},
		Required:   []string{"status"},
	}.Ptr()
	tool.Handler = func(*types.PluginContext, json.RawMessage) (*Result, error) {
		calls++
		return &Result{Content: []Content{{Text: "secret output"}}, StructuredContent: []byte(`{"status":"unexpected"}`)}, nil
	}
	manager, err := NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{tool}})
	require.NoError(t, err)
	input := toolCall(t, tool.Descriptor, `{}`)
	for _, raw := range []string{`{}`, `{"n":"1"}`, `{"n":1,"n":2}`, `{"n":1,"extra":{"x":1,"x":2}}`} {
		input.Arguments = json.RawMessage(raw)
		_, callErr := manager.CallTool(nil, input)
		require.Equal(t, "INVALID_REQUEST", resourcev2.ErrorCode(callErr))
	}
	require.Zero(t, calls)
	input.Arguments = json.RawMessage(`{"n":1}`)
	result, err := manager.CallTool(nil, input)
	require.NoError(t, err)
	require.Equal(t, 1, calls)
	require.True(t, result.IsError)
	require.Equal(t, ErrorOutcomeUnknown, result.ErrorCode)
	require.Empty(t, result.StructuredContent)
	require.NotContains(t, result.Content[0].Text, "secret")
}

func TestUnusableSuccessRemainsUnknownOverGRPC(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result *Result
		code   string
		text   string
	}{
		{name: "missing result", code: ErrorOutcomeUnknown, text: "Tool execution outcome is unknown."},
		{
			name: "schema mismatch",
			result: &Result{
				Content: []Content{{Text: "secret output"}}, StructuredContent: []byte(`{"status":17}`),
			},
			code: ErrorOutcomeUnknown, text: "Tool execution outcome is unknown.",
		},
		{
			name: "invalid UTF-8",
			result: &Result{
				Content: []Content{{Text: "secret\xff"}}, StructuredContent: []byte(`{"status":"ok"}`),
			},
			code: ErrorOutcomeUnknown, text: "Tool execution outcome is unknown.",
		},
		{
			name: "explicit error with malformed content",
			result: &Result{
				Content: []Content{{Text: "secret output"}}, StructuredContent: []byte(`{`), IsError: true,
			},
			code: ErrorExecutionFailed, text: "Tool execution failed.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool := validTool("change", sdkaction.ScopePlugin, sdkaction.EffectWrite)
			tool.OutputSchema = sdkaction.Schema{
				Properties: map[string]sdkaction.SchemaProperty{"status": {Type: sdkaction.SchemaString}},
				Required:   []string{"status"},
			}.Ptr()
			var calls atomic.Int32
			tool.Handler = func(*types.PluginContext, json.RawMessage) (*Result, error) {
				calls.Add(1)
				return tc.result, nil
			}
			manager, err := NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{tool}})
			require.NoError(t, err)
			for _, provider := range []Provider{manager, customProvider(tool)} {
				client := newWireClient(t, provider)
				input := toolCall(t, tool.Descriptor, `{}`)
				wire, err := client.client.CallTool(t.Context(), &toolspb.CallToolRequest{
					Name: input.Name, Arguments: input.Arguments, ContractVersion: ContractVersion,
					ExpectedDescriptorDigest: input.ExpectedDescriptorDigest,
				})
				require.NoError(t, err)
				require.True(t, wire.GetIsError())
				require.Equal(t, tc.code, wire.GetErrorCode())
				require.Empty(t, wire.GetStructuredContent())
				require.Len(t, wire.GetContent(), 1)
				require.Equal(t, tc.text, wire.GetContent()[0].GetText())

				result, dispatched, err := client.CallToolWithDispatch(nil, input)
				require.NoError(t, err)
				require.True(t, dispatched)
				require.Equal(t, &Result{Content: []Content{{Text: tc.text}}, IsError: true, ErrorCode: tc.code}, result)
			}
			require.EqualValues(t, 4, calls.Load())
		})
	}
}

func TestClientUnusablePeerResultIsUnknownAfterDispatch(t *testing.T) {
	tool := validTool("change", sdkaction.ScopePlugin, sdkaction.EffectWrite)
	for _, wire := range []*toolspb.CallToolResponse{
		nil,
		{Content: []*toolspb.ToolContent{{}}},
	} {
		peer := structuredPeer(t, tool.Descriptor, nil)
		peer.result = wire
		client := &PluginClient{client: peer}
		result, dispatched, err := client.CallToolWithDispatch(nil, toolCall(t, tool.Descriptor, `{}`))
		require.NoError(t, err)
		require.True(t, dispatched)
		require.Equal(t, &Result{
			Content: []Content{{Text: "Tool execution outcome is unknown."}}, IsError: true, ErrorCode: ErrorOutcomeUnknown,
		}, result)
		require.Equal(t, 1, peer.calls)
	}
}

func TestHandlerSecretsNeverCrossWire(t *testing.T) {
	for _, handler := range []Handler{
		func(*types.PluginContext, json.RawMessage) (*Result, error) {
			return nil, errors.New("secret bearer token")
		},
		func(*types.PluginContext, json.RawMessage) (*Result, error) {
			return &Result{IsError: true, ErrorCode: "secret code", Content: []Content{{Text: "secret bearer token"}}, StructuredContent: []byte(`{"secret":"token"}`)}, nil
		},
	} {
		tool := validTool("secret", sdkaction.ScopePlugin, sdkaction.EffectRead)
		tool.Handler = handler
		manager, err := NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{tool}})
		require.NoError(t, err)
		client := newWireClient(t, manager)
		result, err := client.CallTool(nil, toolCall(t, tool.Descriptor, `{}`))
		require.NoError(t, err)
		require.Equal(t, ErrorExecutionFailed, result.ErrorCode)
		require.Empty(t, result.StructuredContent)
		require.Equal(t, "Tool execution failed.", result.Content[0].Text)
	}
}

func TestUnsupportedContractRejectedBeforeSideEffects(t *testing.T) {
	var calls atomic.Int32
	tool := validTool("side_effect", sdkaction.ScopePlugin, sdkaction.EffectWrite)
	tool.Handler = func(*types.PluginContext, json.RawMessage) (*Result, error) {
		calls.Add(1)
		return TextResult("ok"), nil
	}
	manager, err := NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{tool}})
	require.NoError(t, err)
	client := newWireClient(t, manager)
	digest := toolDigest(t, tool.Descriptor)
	for _, version := range []uint32{0, 1, 2, 3, 5} {
		_, callErr := client.client.CallTool(context.Background(), &toolspb.CallToolRequest{
			ContractVersion: version, Name: tool.ID, Arguments: []byte(`{}`), ExpectedDescriptorDigest: digest,
		})
		require.Equal(t, codes.FailedPrecondition, status.Code(callErr))
		_, listErr := client.client.ListTools(context.Background(), &toolspb.ListToolsRequest{ContractVersion: version})
		require.Equal(t, codes.FailedPrecondition, status.Code(listErr))
	}
	require.Zero(t, calls.Load())
}

type toolsPeer struct {
	catalog  *toolspb.ListToolsResponse
	result   *toolspb.CallToolResponse
	listHook func()
	calls    int
}

func (p *toolsPeer) ListTools(context.Context, *toolspb.ListToolsRequest, ...grpc.CallOption) (*toolspb.ListToolsResponse, error) {
	if p.listHook != nil {
		p.listHook()
	}
	return p.catalog, nil
}

func (p *toolsPeer) CallTool(context.Context, *toolspb.CallToolRequest, ...grpc.CallOption) (*toolspb.CallToolResponse, error) {
	p.calls++
	return p.result, nil
}

func structuredPeer(t *testing.T, descriptor sdkaction.Descriptor, raw []byte) *toolsPeer {
	t.Helper()
	encoded, err := json.Marshal(descriptor)
	require.NoError(t, err)
	return &toolsPeer{
		catalog: &toolspb.ListToolsResponse{
			ContractVersion: ContractVersion,
			DescriptorsJson: [][]byte{encoded},
		},
		result: &toolspb.CallToolResponse{
			StructuredContent: raw,
			Content:           []*toolspb.ToolContent{{Kind: &toolspb.ToolContent_Text{Text: "secret output"}}},
		},
	}
}

func TestClientChecksToolCatalogLimitsBeforeDecoding(t *testing.T) {
	document := make([]byte, resourcev2.MaxDocumentBytes+1)
	for _, tc := range []struct {
		name string
		raw  [][]byte
	}{
		{"count", make([][]byte, toolspb.MaxCatalogDescriptors+1)},
		{"document bytes", [][]byte{document}},
		{"frame bytes", [][]byte{document[:resourcev2.MaxDocumentBytes], document[:resourcev2.MaxDocumentBytes]}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &PluginClient{client: &toolsPeer{catalog: &toolspb.ListToolsResponse{
				ContractVersion: ContractVersion,
				DescriptorsJson: tc.raw,
			}}}
			result, err := client.ListTools(nil)
			require.Equal(t, codes.ResourceExhausted, status.Code(err))
			require.Nil(t, result)
		})
	}
}

func TestClientChecksCanonicalCatalogSizeAfterDecoding(t *testing.T) {
	// Each literal '<' becomes six bytes in the canonical descriptor JSON.
	raw := wireToolDescriptor("expanded", sdkaction.EffectRead, `{"type":"object"}`, `,"description":"`+strings.Repeat("<", 3<<20)+`"`)
	client := &PluginClient{client: &toolsPeer{catalog: &toolspb.ListToolsResponse{
		ContractVersion: ContractVersion,
		DescriptorsJson: [][]byte{raw},
	}}}
	result, err := client.ListTools(nil)
	require.Equal(t, codes.ResourceExhausted, status.Code(err))
	require.Nil(t, result)
}

func TestClientRejectsDuplicateBeforeDecodingLaterDescriptors(t *testing.T) {
	descriptor := wireToolDescriptor("duplicate", sdkaction.EffectRead, `{"type":"object"}`, "")
	client := &PluginClient{client: &toolsPeer{catalog: &toolspb.ListToolsResponse{
		ContractVersion: ContractVersion,
		DescriptorsJson: [][]byte{descriptor, descriptor, []byte(`{`)},
	}}}
	result, err := client.ListTools(nil)
	require.Equal(t, codes.Internal, status.Code(err))
	require.Equal(t, "Invalid tool catalog.", status.Convert(err).Message())
	require.Nil(t, result)
}

func TestClientRefusesOldPeerBeforeDispatch(t *testing.T) {
	tool := validTool("side_effect", sdkaction.ScopePlugin, sdkaction.EffectWrite)
	peer := structuredPeer(t, tool.Descriptor, nil)
	peer.catalog.ContractVersion = 3
	client := &PluginClient{client: peer}
	result, dispatched, err := client.CallToolWithDispatch(nil, toolCall(t, tool.Descriptor, `{}`))
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	require.Nil(t, result)
	require.False(t, dispatched)
	require.Zero(t, peer.calls)
}

func TestCancellationAtEndOfDiscoveryPreventsToolDispatch(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tool := validTool("side_effect", sdkaction.ScopePlugin, sdkaction.EffectWrite)
	peer := structuredPeer(t, tool.Descriptor, nil)
	peer.listHook = cancel
	client := &PluginClient{client: peer}
	result, dispatched, err := client.CallToolWithDispatch(&types.PluginContext{Context: ctx}, toolCall(t, tool.Descriptor, `{}`))
	require.Equal(t, codes.Canceled, status.Code(err))
	require.Nil(t, result)
	require.False(t, dispatched)
	require.Zero(t, peer.calls)
}

func TestInvalidArgumentsPrecedeNativeAdmission(t *testing.T) {
	tool := validTool("native", sdkaction.ScopeConnection, sdkaction.EffectRead)
	calls := 0
	tool.Handler = func(*types.PluginContext, json.RawMessage) (*Result, error) { calls++; return TextResult("ok"), nil }
	manager, err := NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{tool}})
	require.NoError(t, err)
	// Missing registry and route would fail admission; malformed arguments win first.
	_, err = manager.CallTool(nil, toolCall(t, tool.Descriptor, `{"x":1}`))
	require.ErrorContains(t, err, "Tool arguments do not match")
	require.Zero(t, calls)
}

func TestHandlerCancellationPreservesTransportSemantics(t *testing.T) {
	for _, failure := range []error{fmt.Errorf("secret: %w", context.Canceled), fmt.Errorf("secret: %w", context.DeadlineExceeded), status.Error(codes.Canceled, "secret"), status.Error(codes.DeadlineExceeded, "secret")} {
		tool := validTool("cancel", sdkaction.ScopePlugin, sdkaction.EffectRead)
		tool.Handler = func(*types.PluginContext, json.RawMessage) (*Result, error) { return TextResult("secret"), failure }
		manager, err := NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{tool}})
		require.NoError(t, err)
		input := toolCall(t, tool.Descriptor, `{}`)
		result, err := manager.CallTool(nil, input)
		require.Nil(t, result)
		expected := codes.Canceled
		if errors.Is(failure, context.DeadlineExceeded) || status.Code(failure) == codes.DeadlineExceeded {
			expected = codes.DeadlineExceeded
			require.ErrorIs(t, err, context.DeadlineExceeded)
		} else {
			require.ErrorIs(t, err, context.Canceled)
		}
		client := newWireClient(t, manager)
		result, dispatched, err := client.CallToolWithDispatch(nil, input)
		require.Nil(t, result)
		require.True(t, dispatched)
		require.Equal(t, expected, status.Code(err))
		require.NotContains(t, err.Error(), "secret")
	}
}

func TestHandlerReviewedErrorsKeepSafeClassification(t *testing.T) {
	for _, code := range []string{ErrorUnavailable, ErrorPermissionDenied} {
		tool := validTool("classified", sdkaction.ScopePlugin, sdkaction.EffectRead)
		tool.Handler = func(*types.PluginContext, json.RawMessage) (*Result, error) {
			return nil, resourcev2.NewError(code, "secret diagnostic")
		}
		manager, err := NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{tool}})
		require.NoError(t, err)
		result, err := newWireClient(t, manager).CallTool(nil, toolCall(t, tool.Descriptor, `{}`))
		require.NoError(t, err)
		require.True(t, result.IsError)
		require.Equal(t, code, result.ErrorCode)
		require.NotContains(t, result.Content[0].Text, "secret")
	}
}

func TestStructuredOutputRequiresObjectAtBothBoundaries(t *testing.T) {
	for _, raw := range []string{`[]`, `1`, `"secret"`, `null`, `true`, `{"nested":{"x":1,"x":2}}`, `{"n":1e1000001}`, ``} {
		for _, declared := range []bool{false, true} {
			tool := validTool("object_result", sdkaction.ScopePlugin, sdkaction.EffectRead)
			if declared {
				tool.OutputSchema = sdkaction.Schema{
					Properties: map[string]sdkaction.SchemaProperty{
						"n": {Type: sdkaction.SchemaNumber, Minimum: sdkaction.Number("0")},
					},
				}.Ptr()
			}
			tool.Handler = func(*types.PluginContext, json.RawMessage) (*Result, error) {
				return &Result{StructuredContent: []byte(raw), Content: []Content{{Text: "secret output"}}}, nil
			}
			manager, err := NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{tool}})
			require.NoError(t, err)
			peer := structuredPeer(t, tool.Descriptor, []byte(raw))
			client := &PluginClient{client: peer}
			input := toolCall(t, tool.Descriptor, `{}`)
			for _, call := range []func(*types.PluginContext, CallInput) (*Result, error){manager.CallTool, client.CallTool} {
				result, err := call(nil, input)
				require.NoError(t, err)
				require.Equal(t, raw != "" || declared, result.IsError, "result %q, declared %t", raw, declared)
				require.Empty(t, result.StructuredContent)
				if result.IsError {
					require.Equal(t, ErrorOutcomeUnknown, result.ErrorCode)
					require.NotContains(t, result.Content[0].Text, "secret")
				}
			}
			require.Equal(t, 1, peer.calls)
		}
	}
}

func TestExtremeExponentRejectedBeforeValidationOrHandler(t *testing.T) {
	tool := validTool("numeric_budget", sdkaction.ScopePlugin, sdkaction.EffectRead)
	tool.ParamsSchema = sdkaction.Schema{
		Properties: map[string]sdkaction.SchemaProperty{
			"n": {Type: sdkaction.SchemaNumber, Minimum: sdkaction.Number("0")},
		},
	}.Ptr()
	calls := 0
	tool.Handler = func(*types.PluginContext, json.RawMessage) (*Result, error) { calls++; return TextResult("ok"), nil }
	manager, err := NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{tool}})
	require.NoError(t, err)
	peer := structuredPeer(t, tool.Descriptor, nil)
	client := &PluginClient{client: peer}
	input := toolCall(t, tool.Descriptor, `{}`)
	for _, number := range []string{"1e1000001", "1e-1000001", "1e999999999999999999999999", "1" + strings.Repeat("0", 4096)} {
		input.Arguments = json.RawMessage(`{"n":` + number + `}`)
		_, err := manager.CallTool(nil, input)
		require.Equal(t, "INVALID_REQUEST", resourcev2.ErrorCode(err))
		_, err = client.CallTool(nil, input)
		require.Equal(t, codes.InvalidArgument, status.Code(err))
	}
	require.Zero(t, peer.calls)
	require.Zero(t, calls)
	for _, number := range []string{"9007199254740993", "1e4096", "1e-4096", "-0"} {
		input.Arguments = json.RawMessage(`{"n":` + number + `}`)
		_, err := manager.CallTool(nil, input)
		require.NoError(t, err)
	}
	require.Equal(t, 4, calls)
}

func TestValidationWorkBudgetCombinesSchemaAndInstance(t *testing.T) {
	tool := validTool("array_budget", sdkaction.ScopePlugin, sdkaction.EffectRead)
	tool.ParamsSchema = sdkaction.Schema{
		Properties: map[string]sdkaction.SchemaProperty{
			"items": {Type: sdkaction.SchemaArray, Items: &sdkaction.SchemaProperty{Type: sdkaction.SchemaInteger}},
		},
		Required: []string{"items"},
	}.Ptr()
	raw := `{"items":[` + strings.Repeat("1,", 999) + `1]}`
	require.ErrorContains(t, sdkaction.ValidateJSONValue(*tool.ParamsSchema, []byte(raw)), "work budget")
	manager, err := NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{tool}})
	require.NoError(t, err)
	input := toolCall(t, tool.Descriptor, raw)
	_, err = manager.CallTool(nil, input)
	require.Equal(t, "INVALID_REQUEST", resourcev2.ErrorCode(err))
	input.Arguments = json.RawMessage(`{"items":[1,"2"]}`)
	_, err = manager.CallTool(nil, input)
	require.Equal(t, "INVALID_REQUEST", resourcev2.ErrorCode(err))
	input.Arguments = json.RawMessage(`{"items":[1,2,3]}`)
	result, err := manager.CallTool(nil, input)
	require.NoError(t, err)
	require.False(t, result.IsError)
}

func TestMinLengthCountsCharactersOverWire(t *testing.T) {
	tool := validTool("min_length", sdkaction.ScopePlugin, sdkaction.EffectRead)
	tool.ParamsSchema = sdkaction.Schema{
		Properties: map[string]sdkaction.SchemaProperty{"value": {Type: sdkaction.SchemaString, MinLength: new(uint64(2))}},
		Required:   []string{"value"},
	}.Ptr()
	manager, err := NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{tool}})
	require.NoError(t, err)
	client := newWireClient(t, manager)
	input := toolCall(t, tool.Descriptor, `{"value":"🍎"}`)
	_, dispatched, err := client.CallToolWithDispatch(nil, input)
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	require.False(t, dispatched)
	input.Arguments = json.RawMessage(`{"value":"é🍎"}`)
	result, err := client.CallTool(nil, input)
	require.NoError(t, err)
	require.False(t, result.IsError)
}

type customToolProvider struct {
	catalog []sdkaction.Descriptor
	handler Handler
}

func customProvider(tool Tool) customToolProvider {
	return customToolProvider{catalog: []sdkaction.Descriptor{tool.Descriptor}, handler: tool.Handler}
}

func (p customToolProvider) ListTools(*types.PluginContext) ([]sdkaction.Descriptor, error) {
	out := make([]sdkaction.Descriptor, len(p.catalog))
	for i := range p.catalog {
		out[i] = p.catalog[i].Clone()
	}
	return out, nil
}

func (p customToolProvider) CallTool(ctx *types.PluginContext, input CallInput) (*Result, error) {
	return p.handler(ctx, input.Arguments)
}

func TestToolCatalogLimitsApplyBeforeRegistrationDiscoveryAndDispatch(t *testing.T) {
	for _, tc := range []struct {
		name            string
		additionalCount int
		descriptionSize int
	}{
		{"count", toolspb.MaxCatalogDescriptors, 0},
		{"aggregate bytes", 3, 11 << 20},
		{"descriptor bytes", 1, resourcev2.MaxDocumentBytes},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			tool := validTool("selected", sdkaction.ScopePlugin, sdkaction.EffectRead)
			tool.Handler = func(*types.PluginContext, json.RawMessage) (*Result, error) {
				calls++
				return TextResult("unexpected"), nil
			}
			input := toolCall(t, tool.Descriptor, `{}`)
			tools := make([]Tool, 1+tc.additionalCount)
			catalog := make([]sdkaction.Descriptor, len(tools))
			tools[0], catalog[0] = tool, tool.Descriptor
			tool.Description = strings.Repeat("x", tc.descriptionSize)
			for i := 1; i < len(tools); i++ {
				tool.ID = fmt.Sprintf("entry_%d", i)
				tools[i], catalog[i] = tool, tool.Descriptor
			}
			manager, err := NewManager(logging.NewNop(), PluginOpts{Tools: tools})
			require.ErrorIs(t, err, sdkaction.ErrLimit)
			require.Nil(t, manager)

			server := &PluginServer{Impl: customToolProvider{catalog: catalog, handler: tool.Handler}}
			ctx := context.Background()
			discovery, err := server.ListTools(ctx, &toolspb.ListToolsRequest{ContractVersion: ContractVersion})
			require.Equal(t, codes.ResourceExhausted, status.Code(err))
			require.Nil(t, discovery)
			result, err := server.CallTool(ctx, &toolspb.CallToolRequest{
				ContractVersion:          ContractVersion,
				Name:                     input.Name,
				Arguments:                input.Arguments,
				ExpectedDescriptorDigest: input.ExpectedDescriptorDigest,
			})
			require.Equal(t, codes.ResourceExhausted, status.Code(err))
			require.Nil(t, result)
			require.Zero(t, calls)
		})
	}
}

func TestAgentToolExclusionsDenyDirectDispatch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*sdkaction.Descriptor)
	}{
		{"hidden", func(d *sdkaction.Descriptor) {
			d.Hidden = true
			d.Presentation = &sdkaction.Presentation{Agent: new(true)}
		}},
		{"agent opt-out", func(d *sdkaction.Descriptor) {
			d.Presentation = &sdkaction.Presentation{Agent: new(false)}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			tool := validTool("excluded", sdkaction.ScopePlugin, sdkaction.EffectRead)
			tc.change(&tool.Descriptor)
			tool.Handler = func(*types.PluginContext, json.RawMessage) (*Result, error) {
				calls.Add(1)
				return TextResult("unexpected"), nil
			}
			manager, err := NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{tool}})
			require.NoError(t, err)
			input := toolCall(t, tool.Descriptor, `{}`)
			_, err = manager.CallTool(nil, input)
			require.Equal(t, ErrorPermissionDenied, resourcev2.ErrorCode(err))

			for _, provider := range []Provider{manager, customProvider(tool)} {
				client := newWireClient(t, provider)
				listed, err := client.ListTools(nil)
				require.NoError(t, err)
				require.Equal(t, []sdkaction.Descriptor{tool.Descriptor}, listed)
				_, err = client.CallTool(nil, input)
				require.Equal(t, codes.PermissionDenied, status.Code(err))
				_, err = client.client.CallTool(context.Background(), &toolspb.CallToolRequest{
					ContractVersion:          ContractVersion,
					Name:                     input.Name,
					Arguments:                input.Arguments,
					ExpectedDescriptorDigest: input.ExpectedDescriptorDigest,
				})
				require.Equal(t, codes.PermissionDenied, status.Code(err))
			}
			require.Zero(t, calls.Load())
		})
	}
}

func TestWireDigestAndSchemaFences(t *testing.T) {
	for _, custom := range []bool{false, true} {
		t.Run(map[bool]string{false: "registered", true: "custom provider"}[custom], func(t *testing.T) {
			var calls atomic.Int32
			tool := validTool("pinned", sdkaction.ScopePlugin, sdkaction.EffectWrite)
			tool.OutputSchema = sdkaction.Schema{
				Properties: map[string]sdkaction.SchemaProperty{"ok": {Type: sdkaction.SchemaBoolean}},
				Required:   []string{"ok"},
			}.Ptr()
			tool.Handler = func(_ *types.PluginContext, arguments json.RawMessage) (*Result, error) {
				calls.Add(1)
				if string(arguments) == `{"x":"bad output"}` {
					return &Result{
						StructuredContent: []byte(`{"ok":"secret output"}`),
						Content:           []Content{{Text: "secret output"}},
					}, nil
				}
				return &Result{StructuredContent: []byte(`{"ok":true}`)}, nil
			}
			var provider Provider = customProvider(tool)
			if !custom {
				manager, err := NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{tool}})
				require.NoError(t, err)
				provider = manager
			}
			client := newWireClient(t, provider)
			old := tool.Descriptor.Clone()
			old.Effect = sdkaction.EffectRead
			stale := toolCall(t, old, `{}`)
			_, dispatched, err := client.CallToolWithDispatch(nil, stale)
			require.Equal(t, codes.FailedPrecondition, status.Code(err))
			require.False(t, dispatched)

			ctx := context.Background()
			req := &toolspb.CallToolRequest{ContractVersion: ContractVersion, Name: tool.ID, Arguments: []byte(`{}`)}
			for _, digest := range []string{"", stale.ExpectedDescriptorDigest, "not-a-digest"} {
				req.ExpectedDescriptorDigest = digest
				_, err := client.client.CallTool(ctx, req)
				require.Equal(t, codes.FailedPrecondition, status.Code(err))
			}
			req.ExpectedDescriptorDigest = toolDigest(t, tool.Descriptor)
			req.Arguments = []byte(`{"x":1}`)
			_, err = client.client.CallTool(ctx, req)
			require.Equal(t, codes.InvalidArgument, status.Code(err))
			require.Zero(t, calls.Load())

			req.Arguments = []byte(`{"x":"bad output"}`)
			result, err := client.client.CallTool(ctx, req)
			require.NoError(t, err)
			require.True(t, result.GetIsError())
			require.Equal(t, ErrorOutcomeUnknown, result.GetErrorCode())
			require.Empty(t, result.GetStructuredContent())
			require.Len(t, result.GetContent(), 1)
			require.Equal(t, "Tool execution outcome is unknown.", result.GetContent()[0].GetText())

			req.Arguments = []byte(`{}`)
			result, err = client.client.CallTool(ctx, req)
			require.NoError(t, err)
			require.False(t, result.GetIsError())
			require.Equal(t, `{"ok":true}`, string(result.GetStructuredContent()))
			require.EqualValues(t, 2, calls.Load())
		})
	}
}
