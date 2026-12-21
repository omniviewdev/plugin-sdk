package signalsplugin

import (
	"context"
	"errors"

	"github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
)

// PluginID is the key that the capability is registered under, and the name that a plugin lists in the capabilities of
// its plugin.yaml. A plugin announces it by registering a provider, and no plugin announces it otherwise.
const PluginID = string(capability.Signals)

// Plugin implements the go-plugin interfaces for the signals capability.
type Plugin struct {
	plugin.NetRPCUnsupportedPlugin

	// Impl is the provider that the plugin serves.
	Impl signals.Provider
}

var (
	_ plugin.GRPCPlugin                    = (*Plugin)(nil)
	_ resourcev2.ConnectionContextConsumer = (*Plugin)(nil)
)

// BindConnectionContextProvider forwards the binding of the connections to a provider that consumes it, so that a
// provider reaches the client of its connection.
func (p *Plugin) BindConnectionContextProvider(provider resourcev2.ConnectionContextProvider) {
	if consumer, ok := p.Impl.(resourcev2.ConnectionContextConsumer); ok {
		consumer.BindConnectionContextProvider(provider)
	}
}

// GRPCServer registers the signals service, with the admission of requests of server.go.
func (p *Plugin) GRPCServer(_ *plugin.GRPCBroker, s *grpc.Server) error {
	RegisterServer(s, p.Impl)
	return nil
}

// GRPCClient makes the provider of a plugin that serves the signals service, over the connection.
func (p *Plugin) GRPCClient(_ context.Context, _ *plugin.GRPCBroker, c *grpc.ClientConn) (any, error) {
	return NewClient(c), nil
}

// RegisterPlugin registers the signals capability with the plugin system. It returns an error for a plugin or a
// provider that is nil, and registers nothing then: a plugin announces the capability only by registering a provider.
func RegisterPlugin(p *sdk.Plugin, provider signals.Provider) error {
	if p == nil {
		return errors.New("signals: the plugin is nil")
	}
	if provider == nil {
		return errors.New("signals: the provider is nil")
	}
	p.RegisterCapability(PluginID, &Plugin{Impl: provider})
	return nil
}
