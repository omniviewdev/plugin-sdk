package logsv2

import (
	"context"
	"errors"

	"github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"

	logging "github.com/omniviewdev/plugin-sdk/log"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
)

// PluginID is the key the capability is registered under, beside "log", the key of
// contract v1. A plugin registers the contract it serves; the host asks for this one first.
const PluginID = string(capability.LogV2)

// Plugin implements the hashicorp go-plugin interfaces for the log capability, contract v2.
type Plugin struct {
	plugin.NetRPCUnsupportedPlugin

	Impl Provider
}

var (
	_ plugin.GRPCPlugin                    = (*Plugin)(nil)
	_ resourcev2.ConnectionContextConsumer = (*Plugin)(nil)
)

// BindConnectionContextProvider forwards the source binding to providers that consume it.
func (p *Plugin) BindConnectionContextProvider(provider resourcev2.ConnectionContextProvider) {
	if consumer, ok := p.Impl.(resourcev2.ConnectionContextConsumer); ok {
		consumer.BindConnectionContextProvider(provider)
	}
}

// GRPCServer registers the log service.
func (p *Plugin) GRPCServer(_ *plugin.GRPCBroker, s *grpc.Server) error {
	RegisterLogPluginServer(s, &PluginServer{log: logging.Default().Named("logs.v2.plugin.server"), Impl: p.Impl})
	return nil
}

// GRPCClient creates a remote log provider over the supplied connection.
func (p *Plugin) GRPCClient(_ context.Context, _ *plugin.GRPCBroker, c *grpc.ClientConn) (any, error) {
	client := NewPluginClient(c)
	client.log = logging.Default().Named("logs.v2.plugin.client")
	return client, nil
}

// RegisterPlugin registers the log capability, contract v2, with the plugin system. It returns an
// error, with the class INVALID_REQUEST, for a registration that is beyond the bounds of PluginOpts.
func RegisterPlugin(p *sdk.Plugin, opts PluginOpts) error {
	if p == nil {
		return errors.New("plugin is nil")
	}
	logger := p.Log
	if logger == nil {
		logger = logging.NewNop()
	}
	manager, err := NewManager(ManagerConfig{
		Logger:    logger.Named("logs.v2"),
		Settings:  p.SettingsProvider,
		Resources: opts.Resources,
		Kinds:     opts.Kinds,
	})
	if err != nil {
		return err
	}
	p.RegisterCapability(PluginID, &Plugin{Impl: manager})
	return nil
}
