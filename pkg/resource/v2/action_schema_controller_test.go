package resourcev2

import (
	"context"
	"testing"

	"github.com/omniviewdev/plugin-sdk/internal/actionoutcome"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

func TestControllerActionSchemaValidation(t *testing.T) {
	for _, invalidInput := range []bool{false, true} {
		t.Run(map[bool]string{false: "output", true: "input"}[invalidInput], func(t *testing.T) {
			cfg := controllerConfig()
			called := false
			descriptor := sdkaction.Descriptor{ID: "run", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectRead, OutputSchema: (&sdkaction.Schema{}).Ptr()}
			if invalidInput {
				descriptor.ParamsSchema = (&sdkaction.Schema{Properties: map[string]sdkaction.SchemaProperty{"name": {Type: sdkaction.SchemaString}}, Required: []string{"name"}}).Ptr()
			}
			cfg.Registrations = []Registration[string]{
				{
					Type:    "opaque/type",
					Actions: []sdkaction.Descriptor{descriptor},
					Action: func(context.Context, *string, ActionRequest) (Value, error) {
						called = true
						return Value{Kind: "string", String: "invalid object output"}, nil
					},
				},
			}
			controller := newTestController(t, cfg)
			request := ActionRequest{
				Route:     controllerTarget().Route,
				Reference: ResourceReference{Address: controllerAddress()},
				Action:    "run",
				Input:     Value{Kind: "map"},
			}
			_, err := controller.Action(acceptedControllerContext(context.Background(), t, controller), request)
			want := "INTERNAL"
			if invalidInput {
				want = "INVALID_REQUEST"
			}
			if ErrorCode(err) != want || actionoutcome.IsUnknown(err) == invalidInput {
				t.Fatalf("schema violation = %v, want %s (dispatched = %v)", err, want, !invalidInput)
			}
			if called == invalidInput {
				t.Fatalf("wrong dispatch state: called=%v", called)
			}
		})
	}
}
