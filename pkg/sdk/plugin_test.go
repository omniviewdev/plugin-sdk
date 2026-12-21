package sdk

import (
	"encoding/json"
	"testing"

	"github.com/hashicorp/go-plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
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

// A plugin built on this SDK announces no capability that a host built on SDK v0.58.0 does not know: every name it
// reports is on the capability list, and "tools", the one name that list lost, is not among them. A v0.58.0 host
// therefore loads it as it loads any plugin, whatever the plugin registers.
func TestLifecycleAnnouncesOnlyListedCapabilities(t *testing.T) {
	p := &Plugin{meta: config.PluginMeta{ID: "test-plugin", Version: "1.0.0"}}
	for _, name := range capability.Names() {
		if capability.Capability(name).IsBackend() {
			p.RegisterCapability(name, nil)
		}
	}
	p.registerLifecycle()
	lc, ok := p.pluginMap["lifecycle"].(*lifecycle.Plugin)
	require.True(t, ok)
	caps, err := lc.Impl.GetCapabilities(t.Context(), &emptypb.Empty{})
	require.NoError(t, err)
	require.NotEmpty(t, caps.GetCapabilities())
	require.NotContains(t, caps.GetCapabilities(), "tools")
	for _, name := range caps.GetCapabilities() {
		_, listed := capability.Parse(name)
		require.True(t, listed, name)
	}
}

// RegisterCapability takes any name, so the raw path can still register one the capability list does not know,
// "tools" among them. The lifecycle service refuses to start with it: such a name is never announced to a host.
func TestRawRegistrationOfAnUnlistedCapabilityDoesNotStart(t *testing.T) {
	for _, name := range []string{"tools", "gadget"} {
		p := &Plugin{meta: config.PluginMeta{ID: "test-plugin", Version: "1.0.0"}}
		p.RegisterCapability("resource", nil)
		p.RegisterCapability(name, nil)
		p.registerLifecycle()
		lc, ok := p.pluginMap["lifecycle"].(*lifecycle.Plugin)
		require.True(t, ok)
		err := lc.GRPCServer(nil, grpc.NewServer())
		require.ErrorContains(t, err, "unknown capability", name)
		require.NotContains(t, err.Error(), name)
	}
}

// A manifest cannot make a plugin claim a protocol its code was not built for.
// The JSON snapshot decode is lenient, so it is the way a stale value could
// still arrive.
func TestRegisterLifecycleIgnoresAManifestProtocolVersion(t *testing.T) {
	var meta config.PluginMeta
	require.NoError(t, json.Unmarshal([]byte(`{"id":"test-plugin","sdk_protocol_version":3}`), &meta))
	p := &Plugin{pluginMap: map[string]plugin.Plugin{}, meta: meta}
	p.registerLifecycle()

	lc, ok := p.pluginMap["lifecycle"].(*lifecycle.Plugin)
	require.True(t, ok)
	assert.Equal(t, int32(1), lc.Impl.SDKProtocolVersion)
}
