package plugin

import (
	"context"
	"reflect"
	"testing"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// A descriptor that follows is JSON like any other, so it crosses the wire without a new field and with wire 5
// unchanged: discovery returns what the plugin declared, and a run that pins the discovered descriptor is admitted.
func TestDescriptorThatFollowsCrossesTheWire(t *testing.T) {
	declared := sdkaction.Descriptor{
		ID: "follow", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectRead,
		Follows: &sdkaction.Follows{
			Self: true, Types: []string{"opaque/type", "opaque/other"}, Where: sdkaction.FollowNamed, Dimension: "group",
		},
		MinIntervalMs: 2000,
	}
	c := scriptedPair(t, &scriptedActions{
		descriptors: []sdkaction.Descriptor{declared},
		finite: func(context.Context, resourcev2.ActionRequest) (resourcev2.Value, error) {
			return resourcev2.Value{Kind: "string", String: "answer"}, nil
		},
	})
	ctx, in, typ := discoverPreparedAction(t, t.Context(), c, declared)
	if !reflect.DeepEqual(*in.ExpectedDescriptor, declared) {
		t.Fatalf("discovered %+v, declared %+v", *in.ExpectedDescriptor, declared)
	}
	result := runPreparedAction(ctx, c, in, typ, false)
	if result.err != nil || result.value.String != "answer" {
		t.Fatalf("run = %+v, %v", result.value, result.err)
	}
}
