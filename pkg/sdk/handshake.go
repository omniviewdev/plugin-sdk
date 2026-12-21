package sdk

import "github.com/hashicorp/go-plugin"

// HandshakeConfig returns the go-plugin handshake of the plugin with the given
// ID. The magic cookie value is the plugin ID alone (not the version), so a
// version bump does not force a rebuild just for the handshake. Version
// negotiation is handled by the PluginLifecycle.GetInfo() RPC.
// HandshakeConfig panics when id is empty.
func HandshakeConfig(id string) plugin.HandshakeConfig {
	if id == "" {
		panic("plugin ID must be set")
	}

	return plugin.HandshakeConfig{
		ProtocolVersion:  CurrentProtocolVersion,
		MagicCookieKey:   "OMNIVIEW",
		MagicCookieValue: id,
	}
}
