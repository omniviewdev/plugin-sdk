package action_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
)

func TestAnActionNamesTheOneThatTakesItBack(t *testing.T) {
	suspend := action.Descriptor{
		ID: "suspend", Label: "Suspend", Scope: action.ScopeInstance, Effect: action.EffectWrite, ReversedBy: "resume",
	}
	require.NoError(t, action.Validate(suspend))

	raw, err := json.Marshal(suspend)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"reversedBy":"resume"`)
	var read action.Descriptor
	require.NoError(t, json.Unmarshal(raw, &read))
	assert.Equal(t, suspend, read)
	assert.Equal(t, suspend, suspend.Clone())
	size, err := action.DescriptorJSONSize(suspend)
	require.NoError(t, err)
	assert.Equal(t, len(raw), size)

	without := suspend.WithoutReversedBy()
	assert.Empty(t, without.ReversedBy)
	assert.Equal(t, "resume", suspend.ReversedBy, "the descriptor itself is not changed")

	for name, change := range map[string]func(*action.Descriptor){
		"itself":          func(d *action.Descriptor) { d.ReversedBy = d.ID },
		"blank":           func(d *action.Descriptor) { d.ReversedBy = " " },
		"a space":         func(d *action.Descriptor) { d.ReversedBy = "re sume" },
		"a control":       func(d *action.Descriptor) { d.ReversedBy = "resume\n" },
		"too long":        func(d *action.Descriptor) { d.ReversedBy = strings.Repeat("r", 257) },
		"not UTF-8":       func(d *action.Descriptor) { d.ReversedBy = "r\xff" },
		"on a read":       func(d *action.Descriptor) { d.Effect = action.EffectRead },
		"on an open page": func(d *action.Descriptor) { d.Effect = action.EffectOpenUI },
	} {
		changed := suspend
		change(&changed)
		assert.Error(t, action.Validate(changed), name)
	}
}
