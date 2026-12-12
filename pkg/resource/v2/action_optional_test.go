package resourcev2

import (
	"context"
	"encoding/json"
	"testing"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

type optionalActionCatalog struct{ descriptors []sdkaction.Descriptor }

func (p optionalActionCatalog) GetActions(context.Context, AccessRoute, string) ([]sdkaction.Descriptor, error) {
	return p.descriptors, nil
}

func TestActionWithoutDiscoveryDoesNotInventDescriptor(t *testing.T) {
	request := typeActionRequest()
	descriptor, err := ResolveActionDescriptor(context.Background(), struct{}{}, request, false)
	if err != nil || descriptor != nil {
		t.Fatalf("unexpected discovery: %#v %v", descriptor, err)
	}
	request.ExpectedDescriptor = &sdkaction.Descriptor{ID: request.Action, Scope: sdkaction.ScopeType, Effect: sdkaction.EffectRead}
	_, err = ResolveActionDescriptor(context.Background(), struct{}{}, request, false)
	assertControllerCode(t, err, "RESET_REQUIRED")
}

func TestNativeControllerActionWithoutDiscovery(t *testing.T) {
	calls := 0
	cfg := controllerConfig()
	cfg.Registrations = []Registration[string]{{
		Type: "opaque/type",
		Action: func(context.Context, *string, ActionRequest) (Value, error) {
			calls++
			return Value{Kind: "null"}, nil
		},
	}}
	controller := newTestController(t, cfg)
	ctx := acceptedControllerContext(context.Background(), t, controller)
	request := ActionRequest{
		Route:     controllerTarget().Route,
		Reference: controllerRecord().Reference,
		Action:    "native",
		Input:     Value{Kind: "null"},
	}
	if _, err := controller.Action(ctx, request); err != nil {
		t.Fatal(err)
	}
	request.ExpectedDescriptor = &sdkaction.Descriptor{ID: request.Action, Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectRead}
	if _, err := controller.Action(ctx, request); ErrorCode(err) != "RESET_REQUIRED" {
		t.Fatalf("missing expectation: %v", err)
	}
	if calls != 1 {
		t.Fatalf("native calls = %d", calls)
	}
}

func TestExpectedActionDescriptorJSONSemanticEquality(t *testing.T) {
	actual := sdkaction.Descriptor{
		ID:           "run",
		Scope:        sdkaction.ScopeType,
		Effect:       sdkaction.EffectRead,
		ParamsSchema: &sdkaction.Schema{Properties: map[string]sdkaction.SchemaProperty{}, Required: []string{}},
	}
	encoded, err := json.Marshal(actual)
	if err != nil {
		t.Fatal(err)
	}
	var expected sdkaction.Descriptor
	if err = json.Unmarshal(encoded, &expected); err != nil {
		t.Fatal(err)
	}
	if expected.ParamsSchema == nil || expected.ParamsSchema.Properties == nil || expected.ParamsSchema.Required == nil {
		t.Fatal("JSON round trip lost explicitly empty schema members")
	}
	request := typeActionRequest()
	request.Input = Value{Kind: "map", Map: map[string]Value{}}
	request.ExpectedDescriptor = &expected
	provider := optionalActionCatalog{descriptors: []sdkaction.Descriptor{actual}}
	if _, err = ResolveActionDescriptor(context.Background(), provider, request, false); err != nil {
		t.Fatal(err)
	}
	calls := 0
	controller := scopedActionController(t, actual, expected, &calls)
	discovered, err := controller.GetActions(context.Background(), controllerTarget().Route, "opaque/type")
	if err != nil || len(discovered) != 1 {
		t.Fatalf("semantic duplicates conflicted: %#v %v", discovered, err)
	}
	for name, change := range map[string]func(*sdkaction.Descriptor){
		"omitted properties": func(d *sdkaction.Descriptor) { d.ParamsSchema.Properties = nil },
		"omitted required":   func(d *sdkaction.Descriptor) { d.ParamsSchema.Required = nil },
		"changed effect":     func(d *sdkaction.Descriptor) { d.Effect = sdkaction.EffectWrite },
	} {
		t.Run(name, func(t *testing.T) {
			drifted := actual.Clone()
			change(&drifted)
			provider.descriptors[0] = drifted
			_, err := ResolveActionDescriptor(context.Background(), provider, request, false)
			assertControllerCode(t, err, "RESET_REQUIRED")
		})
	}
}
