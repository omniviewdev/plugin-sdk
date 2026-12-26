package action_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
)

// An action for agents alone that no agent is offered would be an action for nobody.
func TestAnAgentOnlyActionIsOfferedToAgents(t *testing.T) {
	off, on := false, true
	declared := action.Descriptor{
		ID: "restart", Label: "Restart", Scope: action.ScopeInstance, Effect: action.EffectWrite,
		ParamsSchema: &action.Schema{}, Presentation: &action.Presentation{AgentOnly: true},
	}
	for name, test := range map[string]struct {
		change   func(*action.Descriptor)
		admitted bool
	}{
		"as it is":         {func(*action.Descriptor) {}, true},
		"agents asked for": {func(d *action.Descriptor) { d.Presentation.Agent = &on }, true},
		"no palette":       {func(d *action.Descriptor) { d.Presentation.Palette = &off }, true},
		"on a type":        {func(d *action.Descriptor) { d.Scope = action.ScopeType }, true},
		"on a connection":  {func(d *action.Descriptor) { d.Scope = action.ScopeConnection }, false},
		"of the plugin":    {func(d *action.Descriptor) { d.Scope = action.ScopePlugin }, false},
		"on a connection, agents asked for": {func(d *action.Descriptor) {
			d.Scope, d.Presentation.Agent = action.ScopeConnection, &on
		}, true},
		"of the plugin, agents asked for": {func(d *action.Descriptor) {
			d.Scope, d.Presentation.Agent = action.ScopePlugin, &on
		}, true},
		"agents opted out":   {func(d *action.Descriptor) { d.Presentation.Agent = &off }, false},
		"hidden":             {func(d *action.Descriptor) { d.Hidden = true }, false},
		"a stream":           {func(d *action.Descriptor) { d.Streaming = true }, false},
		"no params schema":   {func(d *action.Descriptor) { d.ParamsSchema = nil }, false},
		"a view of the page": {func(d *action.Descriptor) { d.Effect = action.EffectOpenUI }, false},
	} {
		t.Run(name, func(t *testing.T) {
			d := declared.Clone()
			test.change(&d)
			err := action.Validate(d)
			if !test.admitted {
				require.ErrorContains(t, err, "agent-only")
				return
			}
			require.NoError(t, err)
			require.True(t, d.AgentEligible())
			require.False(t, d.PersonEligible())
			raw, err := json.Marshal(d)
			require.NoError(t, err)
			var read action.Descriptor
			require.NoError(t, json.Unmarshal(raw, &read))
			require.Equal(t, d, read)
		})
	}
}

// Absent and false are one: as every action was before the member.
func TestAnActionIsForPeopleUnlessItSaysOtherwise(t *testing.T) {
	for _, p := range []*action.Presentation{nil, {}, {Primary: true}} {
		d := action.Descriptor{Presentation: p}
		require.True(t, d.PersonEligible())
		require.Equal(t, d, d.WithoutAgentOnly())
	}
	require.False(t, action.Descriptor{Hidden: true}.PersonEligible())
	raw, err := json.Marshal(action.Presentation{Primary: true})
	require.NoError(t, err)
	require.JSONEq(t, `{"primary":true}`, string(raw))
}
