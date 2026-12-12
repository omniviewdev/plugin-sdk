package resourcev2

import (
	"context"
	"reflect"
	"testing"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

func scopedActionScope(region string) QueryScope {
	values := []string{region}
	return QueryScope{{Dimension: "region", Match: ScopeOneOf, Values: &values}}
}

func scopedActionController(t *testing.T, west, east sdkaction.Descriptor, calls *int) *Controller[string] {
	t.Helper()
	cfg := controllerConfig()
	original := cfg.Catalog
	cfg.Catalog = func(ctx context.Context, request CatalogRequest) (Catalog, error) {
		catalog, err := original(ctx, request)
		catalog.Types[0].QueryDimensions = []Dimension{{Name: "region"}}
		catalog.Types[0].Capabilities = []Capability{
			{Operation: OperationAction, Scope: QueryScope{{Dimension: "region", Match: ScopeAny}}},
		}
		return catalog, err
	}
	for i, descriptor := range []sdkaction.Descriptor{west, east} {
		region := []string{"west", "east"}[i]
		cfg.Registrations = append(cfg.Registrations, Registration[string]{
			Type: "opaque/type", Scope: scopedActionScope(region), Actions: []sdkaction.Descriptor{descriptor},
			Action: func(context.Context, *string, ActionRequest) (Value, error) {
				(*calls)++
				return Value{Kind: "null"}, nil
			},
		})
	}
	return newTestController(t, cfg)
}

func scopedActionRequest(region string, input Value) ActionRequest {
	return ActionRequest{
		Route: controllerTarget().Route,
		TypeTarget: &TypeActionTarget{
			Provider:  "test",
			Authority: "authority",
			Type:      "opaque/type",
			Scope:     scopedActionScope(region),
		},
		Action: "run",
		Input:  input,
	}
}

func TestScopedActionsDeduplicateIdenticalDiscovery(t *testing.T) {
	calls := 0
	descriptor := sdkaction.Descriptor{ID: "run", Scope: sdkaction.ScopeType, Effect: sdkaction.EffectRead}
	controller := scopedActionController(t, descriptor, descriptor, &calls)
	descriptors, err := controller.GetActions(context.Background(), controllerTarget().Route, "opaque/type")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(descriptors, []sdkaction.Descriptor{descriptor}) {
		t.Fatalf("discovery = %#v", descriptors)
	}
	ctx := acceptedControllerContext(context.Background(), t, controller)
	for _, region := range []string{"west", "east"} {
		if _, err := ResolveActionDescriptor(
			ctx,
			controller,
			scopedActionRequest(region, Value{Kind: "null"}),
			false,
		); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 0 {
		t.Fatal("descriptor resolution dispatched native action")
	}
}

func TestScopedActionsKeepConflictingSchemasRequestSpecific(t *testing.T) {
	calls := 0
	descriptor := func(kind string) sdkaction.Descriptor {
		return sdkaction.Descriptor{ID: "run", Scope: sdkaction.ScopeType, Effect: sdkaction.EffectRead, ParamsSchema: &sdkaction.Schema{
			Properties: map[string]sdkaction.SchemaProperty{"input": {Type: sdkaction.SchemaType(kind)}}, Required: []string{"input"},
		}}
	}
	west, east := descriptor("string"), descriptor("boolean")
	controller := scopedActionController(t, west, east, &calls)
	unrelated := sdkaction.Descriptor{ID: "inspect", Scope: sdkaction.ScopeType, Effect: sdkaction.EffectRead}
	controller.cfg.Registrations[0].Actions = append(controller.cfg.Registrations[0].Actions, unrelated)
	descriptors, err := controller.GetActions(context.Background(), controllerTarget().Route, "opaque/type")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(descriptors, []sdkaction.Descriptor{unrelated}) {
		t.Fatalf("conflicting action widened or unrelated action lost: %#v", descriptors)
	}
	ctx := acceptedControllerContext(context.Background(), t, controller)
	input := Value{Kind: "map", Map: map[string]Value{"input": {Kind: "string", String: "west"}}}
	selected, err := ResolveActionDescriptor(ctx, controller, scopedActionRequest("west", input), false)
	if err != nil {
		t.Fatal(err)
	}
	if selected == nil || !reflect.DeepEqual(*selected, west) {
		t.Fatal("selected wrong scoped schema")
	}
	if _, err = ResolveActionDescriptor(ctx, controller, scopedActionRequest("east", input), false); err == nil {
		t.Fatal("accepted input against wrong scoped schema")
	}
	if _, err = controller.Action(ctx, scopedActionRequest("west", input)); err != nil {
		t.Fatal(err)
	}
	if _, err = controller.Action(ctx, scopedActionRequest("east", input)); err == nil {
		t.Fatal("native dispatch accepted wrong scoped input")
	}
	if calls != 1 {
		t.Fatalf("native calls = %d", calls)
	}
}
