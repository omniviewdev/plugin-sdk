package action_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

func planned(params *sdkaction.Schema) sdkaction.Descriptor {
	return sdkaction.Descriptor{
		ID: "set-limits", Label: "Set limits", Scope: sdkaction.ScopeConnection,
		Effect: sdkaction.EffectWrite, ConnectionOwner: "owner",
		Accepts: &sdkaction.Accepts{Types: []string{"nodepools"}, Selection: sdkaction.SelectOne}, ParamsSchema: params,
	}
}

func field(typ sdkaction.SchemaType, path string) *sdkaction.Schema {
	return &sdkaction.Schema{Properties: map[string]sdkaction.SchemaProperty{"cpu": {Type: typ, Path: path}}}
}

func TestAParameterOfAPlannedActionNamesWhereItsValueStands(t *testing.T) {
	d := planned(field(sdkaction.SchemaString, "/spec/disruption/budgets/0/nodes"))
	require.NoError(t, sdkaction.Validate(d))
	encoded, err := json.Marshal(d)
	require.NoError(t, err)
	var back sdkaction.Descriptor
	require.NoError(t, json.Unmarshal(encoded, &back))
	require.Equal(t, "/spec/disruption/budgets/0/nodes", back.ParamsSchema.Properties["cpu"].Path)

	require.Empty(t, d.WithoutFormPaths().ParamsSchema.Properties["cpu"].Path)
	require.NotEmpty(t, d.ParamsSchema.Properties["cpu"].Path, "the declaration was changed")
}

func TestAPathThatNoHostCanReadIsRefused(t *testing.T) {
	for name, d := range map[string]sdkaction.Descriptor{
		"not a pointer":       planned(field(sdkaction.SchemaString, "spec/limits")),
		"the root":            planned(field(sdkaction.SchemaString, "/")),
		"a bad escape":        planned(field(sdkaction.SchemaString, "/a~2")),
		"a control character": planned(field(sdkaction.SchemaString, "/a\n")),
		"on an object":        planned(field(sdkaction.SchemaObject, "/spec")),
		"with a default": planned(&sdkaction.Schema{Properties: map[string]sdkaction.SchemaProperty{
			"cpu": {Type: sdkaction.SchemaString, Path: "/spec", Default: json.RawMessage(`"1"`)},
		}}),
		"required": planned(&sdkaction.Schema{
			Required: []string{"cpu"}, Properties: field(sdkaction.SchemaString, "/spec").Properties,
		}),
		"within a parameter": planned(&sdkaction.Schema{Properties: map[string]sdkaction.SchemaProperty{"limits": {
			Type: sdkaction.SchemaObject, Properties: field(sdkaction.SchemaString, "/spec").Properties,
		}}}),
		"without chosen objects": {
			ID: "a", Label: "A", Scope: sdkaction.ScopeConnection, Effect: sdkaction.EffectWrite,
			ParamsSchema: field(sdkaction.SchemaString, "/spec"),
		},
	} {
		require.Error(t, sdkaction.Validate(d), name)
	}
}
