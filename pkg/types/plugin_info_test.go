package types_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
)

// The wire form of PluginInfo is what the host's frontend reads. Moving the
// capability type to its own package must not change it.
func TestPluginInfoJSONGolden(t *testing.T) {
	info := types.PluginInfo{
		ID:           "acme",
		Metadata:     config.PluginMeta{ID: "acme"},
		Phase:        "Running",
		Enabled:      true,
		Capabilities: []capability.Capability{capability.Resource, capability.LogV2, capability.Themes},
	}
	data, err := json.Marshal(info)
	require.NoError(t, err)

	var wire map[string]any
	require.NoError(t, json.Unmarshal(data, &wire))
	require.Equal(t, []any{"resource", "log.v2", "themes"}, wire["capabilities"])
	require.Equal(t, "acme", wire["id"])
	require.Equal(t, "Running", wire["phase"])
	require.Equal(t, true, wire["enabled"])
	require.Equal(t, false, wire["devMode"])
	require.NotContains(t, wire, "devPath")
	require.NotContains(t, wire, "lastError")

	var back types.PluginInfo
	require.NoError(t, json.Unmarshal(data, &back))
	require.Equal(t, info.Capabilities, back.Capabilities)
}
