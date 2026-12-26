package resourcev2

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

func suspendAndResume() []sdkaction.Descriptor {
	return []sdkaction.Descriptor{{
		ID: "suspend", Label: "Suspend", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectWrite,
		ReversedBy: "resume",
	}, {
		ID: "resume", Label: "Resume", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectWrite,
	}}
}

// The action that ReversedBy names is checked where the plugin declares its actions.
func TestReversedByNamesAWriteThatAPersonCanRun(t *testing.T) {
	for name, test := range map[string]struct {
		change   func(opposite *sdkaction.Descriptor) (listed bool)
		declared bool
	}{
		"a write":       {func(*sdkaction.Descriptor) bool { return true }, true},
		"destructive":   {func(o *sdkaction.Descriptor) bool { destructive(o); return true }, true},
		"not declared":  {func(*sdkaction.Descriptor) bool { return false }, false},
		"a read":        {func(o *sdkaction.Descriptor) bool { o.Effect = sdkaction.EffectRead; return true }, false},
		"another scope": {func(o *sdkaction.Descriptor) bool { o.Scope = sdkaction.ScopeType; return true }, false},
		"hidden":        {func(o *sdkaction.Descriptor) bool { o.Hidden = true; return true }, false},
		"for agents alone": {func(o *sdkaction.Descriptor) bool {
			o.ParamsSchema = &sdkaction.Schema{}
			o.Presentation = &sdkaction.Presentation{AgentOnly: true}
			return true
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			actions := suspendAndResume()
			if !test.change(&actions[1]) {
				actions = actions[:1]
			}
			cfg := controllerConfig()
			cfg.Registrations = []Registration[string]{{
				Type: "opaque/type", Actions: actions,
				Action: func(context.Context, *string, ActionRequest) (Value, error) { return Value{Kind: "null"}, nil },
			}}
			controller, err := NewController(cfg)
			assert.Equal(t, test.declared, err == nil, "%v", err)
			if controller != nil {
				require.NoError(t, controller.Close())
			}
		})
	}
}

func destructive(d *sdkaction.Descriptor) {
	d.Effect = sdkaction.EffectDestructive
	d.Confirmation = &sdkaction.Confirmation{Title: "Stop?", Message: "It stops.", Label: "Stop"}
}

// Rights or an optional part can leave the opposite out of a list: the action stays and keeps the member.
func TestAListWithoutTheOppositeKeepsTheAction(t *testing.T) {
	declared := suspendAndResume()[0]
	request := ActionRequest{
		Route: controllerTarget().Route, Reference: ResourceReference{Address: controllerAddress()}, Action: "suspend",
		Input: Value{Kind: "map"},
	}
	descriptor, err := ResolveActionDescriptor(
		context.Background(), optionalActionCatalog{[]sdkaction.Descriptor{declared}}, request, false,
	)
	require.NoError(t, err)
	assert.Equal(t, "resume", descriptor.ReversedBy)
}

// A host that was sent the action without the member, or without it and whom it is for, pins a run of the declaration.
func TestAPinWithoutReversedByIsARunOfTheDeclaration(t *testing.T) {
	declared := suspendAndResume()[0]
	declared.ParamsSchema = &sdkaction.Schema{}
	declared.Presentation = &sdkaction.Presentation{AgentOnly: true}
	for _, pinned := range []sdkaction.Descriptor{
		declared.WithoutReversedBy(), declared.WithoutReversedBy().WithoutAgentOnly(), declared.WithoutAgentOnly(),
	} {
		assert.True(t, pinsDescriptor(pinned, declared))
	}
	other := declared
	other.ReversedBy = "delete"
	assert.False(t, pinsDescriptor(other, declared))

	presentation := ActivityPresentation{Actions: []ActivityAction{{
		Intent: &ResourceActionIntent{Request: ActionRequest{ExpectedDescriptor: &declared}},
	}}}
	sent := presentation.WithoutFormHints()
	assert.Empty(t, sent.Actions[0].Intent.Request.ExpectedDescriptor.ReversedBy)
	assert.Equal(t, "resume", declared.ReversedBy)
}
