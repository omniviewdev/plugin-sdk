package resourcev2

import (
	"context"
	"testing"
)

// streamingWrapper mirrors providers that embed *Controller to extend it, so the
// Controller's descriptor resolver is promoted onto them.
type streamingWrapper struct {
	*Controller[string]
}

func noopStream(context.Context, *string, ActionRequest, chan<- ActionEvent) error { return nil }

func noopAction(context.Context, *string, ActionRequest) (Value, error) {
	return Value{Kind: "null"}, nil
}

func laneRequest(action string) ActionRequest {
	return ActionRequest{
		Route:     controllerTarget().Route,
		Reference: ResourceReference{Address: controllerAddress()},
		Action:    action,
		Input:     Value{Kind: "null"},
	}
}

func TestWrappedControllerResolvesActionDescriptorsOnEachLane(t *testing.T) {
	cfg := controllerConfig()
	cfg.Registrations = []Registration[string]{{
		Type: "opaque/type",
		Actions: []ActionDescriptor{
			{ID: "stream", Scope: ActionScopeInstance, Streaming: true},
			{ID: "run", Scope: ActionScopeInstance},
		},
		Action:       noopAction,
		StreamAction: noopStream,
	}}
	provider := streamingWrapper{newTestController(t, cfg)}
	ctx := acceptedControllerContext(context.Background(), t, provider)

	descriptor, err := ResolveActionDescriptor(ctx, provider, laneRequest("stream"), true)
	if err != nil {
		t.Fatalf("streaming descriptor rejected: %v", err)
	}
	if descriptor == nil || !descriptor.Streaming {
		t.Fatalf("descriptor = %+v, want streaming", descriptor)
	}
	if _, err := AdmitStreamingAction(ctx, provider, laneRequest("stream")); err != nil {
		t.Fatalf("streaming admission failed: %v", err)
	}

	_, err = ResolveActionDescriptor(ctx, provider, laneRequest("run"), true)
	assertControllerCode(t, err, "UNSUPPORTED")
	_, err = ResolveActionDescriptor(ctx, provider, laneRequest("stream"), false)
	assertControllerCode(t, err, "UNSUPPORTED")
	_, err = ResolveActionDescriptor(ctx, provider, laneRequest("missing"), true)
	assertControllerCode(t, err, "UNSUPPORTED")
}

// A descriptor advertises a lane only when its registration holds the handler of
// that lane: resolving it, like dispatching it, is UNSUPPORTED otherwise.
func TestRegistrationWithoutTheHandlerOfALaneIsUnsupportedOnIt(t *testing.T) {
	for name, tc := range map[string]struct {
		registration Registration[string]
		descriptor   ActionDescriptor
		streaming    bool
	}{
		"streaming action without StreamAction": {
			registration: Registration[string]{Action: noopAction},
			descriptor:   ActionDescriptor{ID: "go", Scope: ActionScopeInstance, Streaming: true},
			streaming:    true,
		},
		"finite action without Action": {
			registration: Registration[string]{StreamAction: noopStream},
			descriptor:   ActionDescriptor{ID: "go", Scope: ActionScopeInstance},
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := controllerConfig()
			tc.registration.Type = "opaque/type"
			tc.registration.Actions = []ActionDescriptor{tc.descriptor}
			cfg.Registrations = []Registration[string]{tc.registration}
			controller := newTestController(t, cfg)
			ctx := acceptedControllerContext(context.Background(), t, controller)
			_, err := ResolveActionDescriptor(ctx, controller, laneRequest("go"), tc.streaming)
			assertControllerCode(t, err, "UNSUPPORTED")
			if tc.streaming {
				err = controller.StreamAction(ctx, laneRequest("go"), make(chan ActionEvent, 1))
			} else {
				_, err = controller.Action(ctx, laneRequest("go"))
			}
			assertControllerCode(t, err, "UNSUPPORTED")
		})
	}
}
