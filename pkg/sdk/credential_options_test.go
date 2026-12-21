package sdk //nolint:testpackage // Inspect the exact options passed by Serve without exporting its private setup.

import (
	"testing"

	"github.com/hashicorp/go-plugin"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
)

func TestServeAddsOnlyCredentialConnectionObserver(t *testing.T) {
	// The existing options are opaque go-plugin-owned objects. No observer,
	// replacement, copy or reordering is allowed for a non-credential server.
	base := []grpc.ServerOption{grpc.MaxRecvMsgSize(1234), grpc.MaxSendMsgSize(2345)}
	p := &Plugin{pluginMap: map[string]plugin.Plugin{"resource": &plugin.NetRPCUnsupportedPlugin{}}}
	plain := p.credentialServerOptions(base)
	require.Len(t, plain, len(base))
	require.Same(t, &base[0], &plain[0], "return the original options slice")
	require.Nil(t, p.credentialServerOptions(nil))
	for i := range base {
		require.Same(t, base[i], plain[i])
	}

	// A nil registration, even if present in the map, is not a transport.
	p.RegisterCapability(capability.Credential.String(), nil)
	require.Same(t, &base[0], &p.credentialServerOptions(base)[0])
	p.RegisterCapability(capability.Credential.String(), &plugin.NetRPCUnsupportedPlugin{})
	with := p.credentialServerOptions(base)
	require.Len(t, with, len(base)+1)
	for i := range base {
		require.Same(t, base[i], with[i])
	}
	require.NotNil(t, with[len(base)]) // The bound transport integration checks the actual connection tag.
}
