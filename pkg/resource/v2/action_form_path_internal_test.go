package resourcev2

import (
	"testing"

	"github.com/stretchr/testify/assert"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

// A host that was sent the action without the paths of its fields pins a run to what it was sent.
func TestARunPinnedWithoutFieldPathsIsARunOfTheDeclaration(t *testing.T) {
	declared := sdkaction.Descriptor{
		ID: "set-limits", Label: "Set limits", Scope: sdkaction.ScopeConnection,
		Effect: sdkaction.EffectWrite, ConnectionOwner: "owner",
		ReversedBy: "clear-limits",
		ParamsSchema: &sdkaction.Schema{Properties: map[string]sdkaction.SchemaProperty{
			"cpu": {Type: sdkaction.SchemaString, Title: "CPU", Path: "/spec/limits/cpu"},
		}},
	}
	older := declared.WithoutFormPaths()
	for _, pinned := range []sdkaction.Descriptor{declared, older, older.WithoutFormHints().WithoutReversedBy()} {
		assert.True(t, pinsDescriptor(pinned, declared))
	}
	other := declared.WithoutFormPaths()
	other.Label = "Set other limits"
	assert.False(t, pinsDescriptor(other, declared))
}
