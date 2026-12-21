package sdk

import (
	"testing"

	"github.com/hashicorp/go-plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/lifecycle"
)

func TestCurrentProtocolVersion_IsOne(t *testing.T) {
	assert.Equal(t, 1, CurrentProtocolVersion)
}

func TestRegisterLifecycle_UseCurrentProtocolVersion(t *testing.T) {
	p := &Plugin{
		pluginMap: map[string]plugin.Plugin{
			"resource": nil, // dummy capability
		},
		meta: config.PluginMeta{ID: "test-plugin", Version: "1.0.0"},
	}
	p.RegisterCapability(capability.Credential.String(), nil)
	p.registerLifecycle()

	lcPlugin, ok := p.pluginMap["lifecycle"]
	require.True(t, ok, "lifecycle should be registered")
	require.NotNil(t, lcPlugin, "lifecycle plugin should not be nil")

	// Verify the server inside uses CurrentProtocolVersion
	lc, ok := lcPlugin.(*lifecycle.Plugin)
	require.True(t, ok, "lifecycle plugin should be *lifecycle.Plugin")
	assert.Equal(t, int32(CurrentProtocolVersion), lc.Impl.SDKProtocolVersion)

	caps, err := lc.Impl.GetCapabilities(t.Context(), &emptypb.Empty{})
	require.NoError(t, err)
	assert.Equal(t, []string{"credential", "resource"}, caps.GetCapabilities())
}

func TestRegisterLifecycleRejectsProtocolOverflow(t *testing.T) {
	p := &Plugin{
		pluginMap: map[string]plugin.Plugin{},
		meta:      config.PluginMeta{SDKProtocolVersion: 1 << 31},
	}
	require.PanicsWithValue(t, "SDK protocol version exceeds lifecycle wire range", func() { p.registerLifecycle() })
	assert.NotContains(t, p.pluginMap, "lifecycle")
}
