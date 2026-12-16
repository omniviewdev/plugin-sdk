package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	logging "github.com/omniviewdev/plugin-sdk/log"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/ident"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

func echoHandler(_ *types.PluginContext, arguments json.RawMessage) (*Result, error) {
	return TextResult(string(arguments)), nil
}

func validTool(id string, scope sdkaction.Scope, effect sdkaction.Effect) Tool {
	return Tool{
		Descriptor: sdkaction.Descriptor{
			ID:          id,
			Label:       id,
			Description: "test tool",
			ParamsSchema: sdkaction.Schema{
				Properties:           map[string]sdkaction.SchemaProperty{"x": {Type: sdkaction.SchemaString}},
				AdditionalProperties: new(false),
			}.Ptr(),
			Scope:  scope,
			Effect: effect,
		},
		Handler: echoHandler,
	}
}

func toolDigest(t testing.TB, descriptor sdkaction.Descriptor) string {
	t.Helper()
	digest, err := sdkaction.DescriptorDigest(descriptor)
	require.NoError(t, err)
	return digest
}

func toolCall(t testing.TB, descriptor sdkaction.Descriptor, arguments string) CallInput {
	t.Helper()
	return CallInput{
		Name:                     descriptor.ID,
		Arguments:                json.RawMessage(arguments),
		ExpectedDescriptorDigest: toolDigest(t, descriptor),
	}
}

func TestNewManagerRejectsInvalidTools(t *testing.T) {
	cases := []struct {
		name   string
		change func(*Tool)
	}{
		{"bad ID", func(tool *Tool) { tool.ID = "Bad-Name" }},
		{"nil handler", func(tool *Tool) { tool.Handler = nil }},
		{"empty scope", func(tool *Tool) { tool.Scope = "" }},
		{"resource scope", func(tool *Tool) { tool.Scope = sdkaction.ScopeInstance }},
		{"missing effect", func(tool *Tool) { tool.Effect = "" }},
		{"unconfirmed destruction", func(tool *Tool) { tool.Effect = sdkaction.EffectDestructive }},
		{"local UI", func(tool *Tool) { tool.Effect = sdkaction.EffectOpenUI }},
		{"streaming", func(tool *Tool) { tool.Streaming = true }},
		{"preview", func(tool *Tool) { tool.Effect, tool.Preview = sdkaction.EffectWrite, sdkaction.PreviewDryRun }},
		{"no parameter declaration", func(tool *Tool) { tool.ParamsSchema = nil }},
		{"unsupported output type", func(tool *Tool) {
			tool.OutputSchema = sdkaction.Schema{Properties: map[string]sdkaction.SchemaProperty{"x": {Type: "null"}}}.Ptr()
		}},
		{"out-of-budget output exponent", func(tool *Tool) {
			tool.OutputSchema = sdkaction.Schema{Properties: map[string]sdkaction.SchemaProperty{
				"x": {Type: sdkaction.SchemaNumber, Minimum: sdkaction.Number("1e1000001")},
			}}.Ptr()
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tool := validTool("test", sdkaction.ScopePlugin, sdkaction.EffectRead)
			tc.change(&tool)
			_, err := NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{tool}})
			require.Error(t, err)
			if tool.Handler != nil {
				require.Error(t, ValidateDescriptor(tool.Descriptor))
			}
		})
	}
}

func TestToolIDsFollowTheToolIDRule(t *testing.T) {
	cases := []struct {
		name string
		id   string
		ok   bool
	}{
		{"lower case letters, digits and underscores", "list_items_2", true},
		{"the longest id", strings.Repeat("a", 64), true},
		{"one byte too long", strings.Repeat("a", 65), false},
		{"empty", "", false},
		{"an upper case letter", "listItems", false},
		{"a hyphen", "list-items", false},
		{"a host id", "omniview/graph.find.v1", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tool := validTool(tc.id, sdkaction.ScopePlugin, sdkaction.EffectRead)
			validateErr := ValidateDescriptor(tool.Descriptor)
			_, newErr := NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{tool}})
			if tc.ok {
				require.NoError(t, validateErr)
				require.NoError(t, newErr)
				return
			}
			want := "tool ID must match " + ident.ToolIDPattern
			require.EqualError(t, validateErr, want)
			require.ErrorContains(t, newErr, want)
		})
	}
}

// A tool is called, never bound to a page: it has no catalog to follow and nothing that runs it again.
func TestToolsHaveNoFollows(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Tool)
	}{
		{"types", func(tool *Tool) {
			tool.Scope = sdkaction.ScopeConnection
			tool.Follows = &sdkaction.Follows{Types: []string{"opaque/type"}, Where: sdkaction.FollowEverywhere}
		}},
		{"minimum interval", func(tool *Tool) { tool.MinIntervalMs = 1000 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool := validTool("test", sdkaction.ScopePlugin, sdkaction.EffectRead)
			tc.change(&tool)
			require.ErrorContains(t, ValidateDescriptor(tool.Descriptor), "tools have no follows")
			_, err := NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{tool}})
			require.ErrorContains(t, err, "tools have no follows")
		})
	}
}

func TestNewManagerRejectsDuplicateIDs(t *testing.T) {
	_, err := NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{
		validTool("same", sdkaction.ScopePlugin, sdkaction.EffectRead),
		validTool("same", sdkaction.ScopeConnection, sdkaction.EffectRead),
	}})
	require.Error(t, err)
}

func TestManagerListToolsKeepsRegistrationOrder(t *testing.T) {
	m, err := NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{
		validTool("zeta", sdkaction.ScopePlugin, sdkaction.EffectRead),
		validTool("alpha", sdkaction.ScopeConnection, sdkaction.EffectRead),
	}})
	require.NoError(t, err)
	descriptors, err := m.ListTools(nil)
	require.NoError(t, err)
	require.Equal(t, []string{"zeta", "alpha"}, []string{descriptors[0].ID, descriptors[1].ID})
	require.Equal(t, sdkaction.ScopeConnection, descriptors[1].Scope)
}

func TestManagerOwnsThePinnedDescriptor(t *testing.T) {
	tool := validTool("immutable", sdkaction.ScopePlugin, sdkaction.EffectRead)
	tool.Presentation = &sdkaction.Presentation{Agent: new(true)}
	minLength := uint64(2)
	tool.ParamsSchema.Properties["x"] = sdkaction.SchemaProperty{Type: sdkaction.SchemaString, MinLength: &minLength}
	tool.OutputSchema = tool.ParamsSchema
	tool.Handler = func(_ *types.PluginContext, arguments json.RawMessage) (*Result, error) {
		return &Result{StructuredContent: arguments}, nil
	}
	input := toolCall(t, tool.Descriptor, `{"x":"original"}`)
	m, err := NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{tool}})
	require.NoError(t, err)

	minLength = 0
	delete(tool.ParamsSchema.Properties, "x")
	listed, err := m.ListTools(nil)
	require.NoError(t, err)
	require.Equal(t, input.ExpectedDescriptorDigest, toolDigest(t, listed[0]))

	listed[0].ParamsSchema.Properties["x"] = sdkaction.SchemaProperty{Type: sdkaction.SchemaInteger}
	listed[0].OutputSchema.Properties["x"] = sdkaction.SchemaProperty{Type: sdkaction.SchemaInteger}
	*listed[0].Presentation.Agent = false
	short := input
	short.Arguments = json.RawMessage(`{"x":"a"}`)
	_, err = m.CallTool(nil, short)
	require.Equal(t, "INVALID_REQUEST", resourcev2.ErrorCode(err))
	result, err := m.CallTool(nil, input)
	require.NoError(t, err)
	require.False(t, result.IsError)
	require.Equal(t, `{"x":"original"}`, string(result.StructuredContent))

	listed, err = m.ListTools(nil)
	require.NoError(t, err)
	require.Equal(t, input.ExpectedDescriptorDigest, toolDigest(t, listed[0]))
}

func TestManagerCallToolErrors(t *testing.T) {
	scoped := validTool("scoped", sdkaction.ScopeConnection, sdkaction.EffectRead)
	plain := validTool("plain", sdkaction.ScopePlugin, sdkaction.EffectRead)
	m, err := NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{scoped, plain}})
	require.NoError(t, err)
	m.BindConnectionContextProvider(toolRegistry(t, nil))

	pc := types.NewPluginContext(context.Background(), "t", nil, nil, nil)
	input := toolCall(t, scoped.Descriptor, `{"x":"1"}`)
	input.Name = "missing"
	_, err = m.CallTool(pc, input)
	require.ErrorIs(t, err, ErrToolNotFound)

	input.Name = scoped.ID
	_, err = m.CallTool(pc, input)
	require.ErrorIs(t, err, ErrConnectionRequired)

	input.Route = &resourcev2.AccessRoute{Connection: "conn-1"}
	res, err := m.CallTool(
		types.NewPluginContextWithConnection(context.Background(), "t", nil, nil, &types.Connection{ID: "conn-1"}),
		input,
	)
	require.NoError(t, err)
	require.JSONEq(t, `{"x":"1"}`, res.Content[0].Text)

	res, err = m.CallTool(pc, toolCall(t, plain.Descriptor, `{}`))
	require.NoError(t, err)
	require.False(t, res.IsError)
}

func TestResultHelpers(t *testing.T) {
	res, err := JSONResult(map[string]any{"a": 1})
	require.NoError(t, err)
	require.JSONEq(t, `{"a":1}`, string(res.StructuredContent))
	require.Equal(t, "{\n  \"a\": 1\n}", res.Content[0].Text)
	require.False(t, res.IsError)

	errRes := ErrorResult("bad %s", "thing")
	require.True(t, errRes.IsError)
	require.Equal(t, "bad thing", errRes.Content[0].Text)
}

func TestValidateDescriptorNeedsOnlyMetadataAndPreservesExactSchema(t *testing.T) {
	exact := sdkaction.Schema{
		Properties: map[string]sdkaction.SchemaProperty{
			"n": {
				Type:    sdkaction.SchemaInteger,
				Minimum: sdkaction.Number("9007199254740993"),
				Maximum: sdkaction.Number("9007199254740993"),
			},
		},
		Required: []string{"n"},
	}
	descriptor := sdkaction.Descriptor{
		ID:           "exact_metadata",
		Scope:        sdkaction.ScopePlugin,
		Effect:       sdkaction.EffectRead,
		ParamsSchema: exact.Ptr(),
		OutputSchema: exact.Ptr(),
	}
	original, err := json.Marshal(descriptor)
	require.NoError(t, err)
	require.NoError(t, ValidateDescriptor(descriptor))
	after, err := json.Marshal(descriptor)
	require.NoError(t, err)
	require.Equal(t, original, after)
	_, err = NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{{Descriptor: descriptor}}})
	require.ErrorContains(t, err, "handler is nil")

	calls := 0
	manager, err := NewManager(logging.NewNop(), PluginOpts{Tools: []Tool{{
		Descriptor: descriptor,
		Handler: func(_ *types.PluginContext, arguments json.RawMessage) (*Result, error) {
			calls++
			return &Result{StructuredContent: arguments}, nil
		},
	}}})
	require.NoError(t, err)
	input := toolCall(t, descriptor, `{"n":9007199254740992}`)
	_, err = manager.CallTool(nil, input)
	require.Error(t, err)
	require.Zero(t, calls)
	input.Arguments = json.RawMessage(`{"n":9007199254740993}`)
	result, err := manager.CallTool(nil, input)
	require.NoError(t, err)
	require.False(t, result.IsError)
	require.Equal(t, 1, calls)
	require.Equal(t, `{"n":9007199254740993}`, string(result.StructuredContent))
}
