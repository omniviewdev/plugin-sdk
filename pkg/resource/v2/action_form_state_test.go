package resourcev2_test

import (
	"testing"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// A form reads its state with no one asked, so only a read of the same object that needs no confirmation
// may be named.
func TestFormStateNamesAReadOfTheSameScope(t *testing.T) {
	scale := sdkaction.Descriptor{
		ID: "scale", Label: "Scale", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectWrite,
		ParamsSchema: &sdkaction.Schema{}, FormState: "read-scale",
	}
	read := sdkaction.Descriptor{ID: "read-scale", Label: "Read", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectRead}
	write := read
	write.Effect = sdkaction.EffectWrite
	route := resourcev2.AccessRoute{Connection: "c"}
	for name, test := range map[string]struct {
		actions  []sdkaction.Descriptor
		admitted bool
	}{
		"a read":     {[]sdkaction.Descriptor{scale, read}, true},
		"not listed": {[]sdkaction.Descriptor{scale}, false},
		"a write":    {[]sdkaction.Descriptor{scale, write}, false},
	} {
		t.Run(name, func(t *testing.T) {
			err := resourcev2.ValidateActionCatalogResponse(route, "widget", test.actions)
			if (err == nil) != test.admitted {
				t.Fatalf("admitted=%v, want %v: %v", err == nil, test.admitted, err)
			}
		})
	}
}
