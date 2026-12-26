package resourcev2

import (
	"testing"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/stretchr/testify/require"
)

func TestMergeScopedActionDescriptorsValidatesCatalog(t *testing.T) {
	destructive := sdkaction.Descriptor{ID: "drop", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectDestructive}
	_, err := mergeScopedActionDescriptors([]Registration[string]{{Actions: []sdkaction.Descriptor{destructive}}})
	require.Equal(t, "INVALID_REQUEST", ErrorCode(err))
	plain := sdkaction.Descriptor{ID: "inspect", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectRead}
	_, err = mergeScopedActionDescriptors([]Registration[string]{{Actions: []sdkaction.Descriptor{plain, plain}}})
	require.Equal(t, "INVALID_REQUEST", ErrorCode(err))
	// The same ID in two registrations stays the scoped merge, not a duplicate.
	out, err := mergeScopedActionDescriptors([]Registration[string]{
		{Actions: []sdkaction.Descriptor{plain}}, {Actions: []sdkaction.Descriptor{plain}},
	})
	require.NoError(t, err)
	require.Equal(t, []sdkaction.Descriptor{plain}, out)
}

func TestActionCatalogResponseEnforcesResourceRouting(t *testing.T) {
	route := AccessRoute{Connection: "connection"}
	instance := sdkaction.Descriptor{ID: "inspect", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectRead}
	typed := sdkaction.Descriptor{ID: "report", Scope: sdkaction.ScopeType, Effect: sdkaction.EffectRead}
	connection := sdkaction.Descriptor{ID: "report", Scope: sdkaction.ScopeConnection, Effect: sdkaction.EffectRead}
	plugin := sdkaction.Descriptor{ID: "report", Scope: sdkaction.ScopePlugin, Effect: sdkaction.EffectRead}
	delegated := connection
	delegated.ConnectionOwner = "resource"
	delegatedInstance := instance
	delegatedInstance.ConnectionOwner = "resource"
	delegatedStream := delegated
	delegatedStream.Streaming = true
	delegatedPreview := delegated
	delegatedPreview.Effect, delegatedPreview.Preview = sdkaction.EffectWrite, sdkaction.PreviewDryRun
	undelegatedStream, undelegatedPreview := delegatedStream, delegatedPreview
	undelegatedStream.ConnectionOwner, undelegatedPreview.ConnectionOwner = "", ""
	colliding := typed
	colliding.ID = instance.ID
	badSchema := &sdkaction.Schema{Properties: map[string]sdkaction.SchemaProperty{
		"nested": {Type: sdkaction.SchemaObject, Required: []string{"name", "name"}},
	}}
	badParams, badOutput, badProgress := typed, typed, typed
	badParams.ParamsSchema = badSchema
	badOutput.OutputSchema = badSchema
	badProgress.Streaming, badProgress.ProgressSchema = true, badSchema
	for _, tc := range []struct {
		name        string
		route       AccessRoute
		typ         string
		descriptors []sdkaction.Descriptor
		code        string
	}{
		{"instance and type", route, "type", []sdkaction.Descriptor{instance, typed}, ""},
		{"ID shared across typed scopes", route, "type", []sdkaction.Descriptor{instance, colliding}, "INVALID_REQUEST"},
		{"malformed parameter schema", route, "type", []sdkaction.Descriptor{instance, badParams}, "INVALID_REQUEST"},
		{"malformed output schema", route, "type", []sdkaction.Descriptor{instance, badOutput}, "INVALID_REQUEST"},
		{"malformed progress schema", route, "type", []sdkaction.Descriptor{instance, badProgress}, "INVALID_REQUEST"},
		{"connection", route, "", []sdkaction.Descriptor{connection}, ""},
		{"plugin", AccessRoute{}, "", []sdkaction.Descriptor{plugin}, ""},
		{"type without route", AccessRoute{}, "type", []sdkaction.Descriptor{typed}, "INVALID_REQUEST"},
		{"connection on typed catalog", route, "type", []sdkaction.Descriptor{instance, connection}, "INVALID_REQUEST"},
		{"instance on connection catalog", route, "", []sdkaction.Descriptor{connection, instance}, "INVALID_REQUEST"},
		{"connection on plugin catalog", AccessRoute{}, "", []sdkaction.Descriptor{connection}, "INVALID_REQUEST"},
		{"connection owner on a connection action", route, "", []sdkaction.Descriptor{delegated}, ""},
		{"streaming connection action with no owner", route, "", []sdkaction.Descriptor{undelegatedStream}, ""},
		{"connection action with a preview and no owner", route, "", []sdkaction.Descriptor{undelegatedPreview}, ""},
		{"owner on an instance action", route, "type", []sdkaction.Descriptor{delegatedInstance}, "INVALID_REQUEST"},
		{"owner on a streaming action", route, "", []sdkaction.Descriptor{delegatedStream}, "INVALID_REQUEST"},
		{"owner on an action with a preview", route, "", []sdkaction.Descriptor{delegatedPreview}, "INVALID_REQUEST"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateActionCatalogResponse(tc.route, tc.typ, tc.descriptors)
			require.Equal(t, tc.code, ErrorCode(err), "%v", err)
		})
	}
}

func TestExpectedDescriptorEqualityCoversNewMembers(t *testing.T) {
	descriptor := sdkaction.Descriptor{
		ID: "run", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectWrite, Streaming: true,
		Confirmation: &sdkaction.Confirmation{Title: "Run", Label: "Run"},
		Cancellation: sdkaction.CancellationStop, DeadlineSeconds: 60, Group: "g",
		Presentation: &sdkaction.Presentation{Primary: true},
	}
	request := instanceActionRequest("")
	request.Input = Value{Kind: "map"}
	expected := descriptor.Clone()
	request.ExpectedDescriptor = &expected
	require.NoError(t, ValidateActionDescriptorRequest(request, descriptor, true))

	off := false
	for name, mutate := range map[string]func(*sdkaction.Descriptor){
		"effect":          func(d *sdkaction.Descriptor) { d.Effect = sdkaction.EffectRead },
		"idempotent":      func(d *sdkaction.Descriptor) { d.Idempotent = true },
		"open world":      func(d *sdkaction.Descriptor) { d.OpenWorld = true },
		"bulk":            func(d *sdkaction.Descriptor) { d.Bulk = true },
		"palette opt-out": func(d *sdkaction.Descriptor) { d.Presentation.Palette = &off },
		"agent opt-out":   func(d *sdkaction.Descriptor) { d.Presentation.Agent = &off },
		"agent only":      func(d *sdkaction.Descriptor) { d.Presentation.AgentOnly = true },
		"hidden":          func(d *sdkaction.Descriptor) { d.Hidden = true },
		"group":           func(d *sdkaction.Descriptor) { d.Group = "h" },
		"order":           func(d *sdkaction.Descriptor) { d.Order = 4 },
		"confirmation":    func(d *sdkaction.Descriptor) { d.Confirmation.Message = "Run the operation." },
		"no confirmation": func(d *sdkaction.Descriptor) { d.Confirmation = nil },
		"cancellation":    func(d *sdkaction.Descriptor) { d.Cancellation = sdkaction.CancellationDetach },
		"deadline":        func(d *sdkaction.Descriptor) { d.DeadlineSeconds = 61 },
		"progress schema": func(d *sdkaction.Descriptor) { d.ProgressSchema = (&sdkaction.Schema{}).Ptr() },
	} {
		t.Run(name, func(t *testing.T) {
			changed := expected.Clone()
			mutate(&changed)
			request.ExpectedDescriptor = &changed
			require.Equal(t, "RESET_REQUIRED", ErrorCode(ValidateActionDescriptorRequest(request, descriptor, true)))
		})
	}
}
