package tools

import (
	"context"
	"errors"

	"github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	_ "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin" // Install strict raw-wire admission.
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostconnections"
	toolspb "github.com/omniviewdev/plugin-sdk/proto/v1/tools"
)

const (
	// PluginID identifies the tools capability in the plugin registry.
	PluginID = "tools"
)

// Provider exposes tool discovery and dispatch to the host.
type Provider interface {
	// ListTools returns an owned snapshot of the available descriptors.
	ListTools(*types.PluginContext) ([]sdkaction.Descriptor, error)
	// CallTool must check the expected digest against the descriptor it dispatches.
	CallTool(*types.PluginContext, CallInput) (*Result, error)
}

// Plugin exposes a tools provider through the go-plugin gRPC transport.
type Plugin struct {
	plugin.Plugin

	Impl Provider
}

// BindConnectionContextProvider forwards native registry binding to the provider.
func (p *Plugin) BindConnectionContextProvider(provider resourcev2.ConnectionContextProvider) {
	if consumer, ok := p.Impl.(resourcev2.ConnectionContextConsumer); ok {
		consumer.BindConnectionContextProvider(provider)
	}
}

// BindHostConnections installs the process-wide callback binding.
func (p *Plugin) BindHostConnections(binding *hostconnections.Binding) {
	if consumer, ok := p.Impl.(interface {
		BindHostConnections(*hostconnections.Binding)
	}); ok {
		consumer.BindHostConnections(binding)
	}
}

// GRPCServer registers the tools provider with the plugin's gRPC server.
func (p *Plugin) GRPCServer(_ *plugin.GRPCBroker, s *grpc.Server) error {
	toolspb.RegisterToolsPluginServer(s, &PluginServer{Impl: p.Impl})
	return nil
}

// GRPCClient creates a tools client for the plugin's gRPC connection.
func (p *Plugin) GRPCClient(
	_ context.Context,
	_ *plugin.GRPCBroker,
	c *grpc.ClientConn,
) (any, error) {
	return &PluginClient{client: toolspb.NewToolsPluginClient(c)}, nil
}

// PluginOpts lists the tools a plugin exposes.
type PluginOpts struct {
	Tools []Tool
}

// RegisterPlugin validates the tools and registers the capability.
func RegisterPlugin(p *sdk.Plugin, opts PluginOpts) error {
	if p == nil {
		return errors.New("plugin is nil")
	}

	impl, err := NewManager(p.Log, opts)
	if err != nil {
		return err
	}

	p.RegisterCapability(PluginID, &Plugin{Impl: impl})
	return nil
}
