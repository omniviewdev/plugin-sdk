package resourcev2

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

// Two that name each other would open each other's state for ever.
func TestOnlyTheActionThatOpensAStateNamesItsOpposite(t *testing.T) {
	actions := suspendAndResume()
	actions[1].ReversedBy = "suspend"
	cfg := controllerConfig()
	cfg.Registrations = []Registration[string]{{
		Type: "opaque/type", Actions: actions,
		Action: func(context.Context, *string, ActionRequest) (Value, error) { return Value{Kind: "null"}, nil },
	}}
	controller, err := NewController(cfg)
	require.Error(t, err)
	require.Nil(t, controller)
}

// The actions of a connection and of the plugin are held to the same rule as those of a type.
func TestReversedByIsCheckedForConnectionAndPluginActions(t *testing.T) {
	for _, scope := range []sdkaction.Scope{sdkaction.ScopeConnection, sdkaction.ScopePlugin} {
		actions := suspendAndResume()
		actions[0].Scope, actions[1].Scope = scope, scope
		require.NoError(t, validateActionRegistration(actions, scope, true, false, false, false, false), scope)
		require.Error(t, validateActionRegistration(actions[:1], scope, true, false, false, false, false), scope)
		actions[1].ReversedBy = "suspend"
		require.Error(t, validateActionRegistration(actions, scope, true, false, false, false, false), scope)
	}
}

// A registration that is built while the plugin runs may leave an action out by rights or an optional part, so it
// never costs the catalog: an opposite that is not there leaves the member, and one that cannot be it takes the member.
func TestADynamicRegistrationNeverRefusesItsActionsForAnOpposite(t *testing.T) {
	for name, test := range map[string]struct {
		change func([]sdkaction.Descriptor) []sdkaction.Descriptor
		kept   []string
	}{
		"both":      {func(a []sdkaction.Descriptor) []sdkaction.Descriptor { return a }, []string{"resume", ""}},
		"not there": {func(a []sdkaction.Descriptor) []sdkaction.Descriptor { return a[:1] }, []string{"resume"}},
		"a read": {func(a []sdkaction.Descriptor) []sdkaction.Descriptor {
			a[1].Effect = sdkaction.EffectRead
			return a
		}, []string{"", ""}},
		"hidden": {func(a []sdkaction.Descriptor) []sdkaction.Descriptor {
			a[1].Hidden = true
			return a
		}, []string{"", ""}},
		"for agents alone": {func(a []sdkaction.Descriptor) []sdkaction.Descriptor {
			a[1].ParamsSchema = &sdkaction.Schema{}
			a[1].Presentation = &sdkaction.Presentation{AgentOnly: true}
			return a
		}, []string{"", ""}},
		"another scope": {func(a []sdkaction.Descriptor) []sdkaction.Descriptor {
			a[1].Scope = sdkaction.ScopeType
			return a
		}, []string{"", ""}},
		"each other": {func(a []sdkaction.Descriptor) []sdkaction.Descriptor {
			a[1].ReversedBy = "suspend"
			return a
		}, []string{"", ""}},
		"a form state that is not there": {func(a []sdkaction.Descriptor) []sdkaction.Descriptor {
			a[0].FormState, a[0].ParamsSchema = "read", &sdkaction.Schema{}
			return a[:1]
		}, []string{"resume"}},
		"a form state that is a write": {func(a []sdkaction.Descriptor) []sdkaction.Descriptor {
			a[0].FormState, a[0].ParamsSchema = "resume", &sdkaction.Schema{}
			return a
		}, []string{"resume", ""}},
	} {
		t.Run(name, func(t *testing.T) {
			declared := test.change(suspendAndResume())
			before := cloneActionDescriptors(declared)
			cfg := controllerConfig()
			cfg.ResolveRegistration = func(context.Context, AccessRoute, string) (Registration[string], error) {
				return Registration[string]{
					Type: "opaque/type", Actions: declared,
					Action: func(context.Context, *string, ActionRequest) (Value, error) { return Value{Kind: "null"}, nil },
				}, nil
			}
			controller := newTestController(t, cfg)
			registrations, err := controller.registrations(context.Background(), controllerTarget().Route, "opaque/type")
			require.NoError(t, err)
			require.Len(t, registrations, 1)
			var kept []string
			for _, action := range registrations[0].Actions {
				kept = append(kept, action.ReversedBy)
				if action.FormState != "" {
					assert.Equal(t, "read", action.FormState, "a form state that cannot be one stays")
				}
			}
			assert.Equal(t, test.kept, kept)
			assert.Equal(t, before, declared, "the plugin's own declarations were changed")
		})
	}
}

// A dynamic registration names an opposite that only a static one has, and there it cannot be one.
func TestAMergedListDropsAnOppositeThatCannotBeOne(t *testing.T) {
	actions := suspendAndResume()
	actions[1].Hidden = true
	handler := func(context.Context, *string, ActionRequest) (Value, error) { return Value{Kind: "null"}, nil }
	cfg := controllerConfig()
	cfg.Registrations = []Registration[string]{{Type: "opaque/type", Actions: actions[1:], Action: handler}}
	cfg.ResolveRegistration = func(context.Context, AccessRoute, string) (Registration[string], error) {
		return Registration[string]{Type: "opaque/type", Actions: actions[:1], Action: handler}, nil
	}
	controller := newTestController(t, cfg)
	listed, err := controller.GetActions(context.Background(), controllerTarget().Route, "opaque/type")
	require.NoError(t, err)
	require.Len(t, listed, 2)
	for _, action := range listed {
		assert.Empty(t, action.ReversedBy, action.ID)
	}
}
