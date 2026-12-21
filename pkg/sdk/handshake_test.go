package sdk_test

import (
	"testing"

	"github.com/hashicorp/go-plugin"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
)

// The handshake is the bytes a host and a plugin compare before any RPC: the
// protocol version, the cookie key and the plugin id as the cookie value. A
// plugin built on an older SDK sends the same three, so a change here stops
// every installed plugin from starting.
func TestHandshakeIsTheProcessHandshakeOfThePluginID(t *testing.T) {
	require.Equal(t, plugin.HandshakeConfig{
		ProtocolVersion:  1,
		MagicCookieKey:   "OMNIVIEW",
		MagicCookieValue: "gadgets",
	}, sdk.HandshakeConfig("gadgets"))
}
