package settings

import (
	"context"

	"github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	settingspb "github.com/omniviewdev/plugin-sdk/proto/v1/settings"
)

const nativeManagedMetadata = "omniview-settings-native-managed"

func nativeManagedAnnounced(ctx context.Context) bool {
	values := metadata.ValueFromIncomingContext(ctx, nativeManagedMetadata)
	return len(values) == 1 && values[0] == "1"
}

func (c *Client) requestContext(ctx context.Context) context.Context {
	if !c.allowNativeManaged {
		return ctx
	}
	return metadata.AppendToOutgoingContext(ctx, nativeManagedMetadata, "1")
}

// SettingsPlugin serves or consumes settings through [plugin.Plugin] gRPC integration.
type SettingsPlugin struct {
	plugin.Plugin

	// Concrete implementation, written in Go. This is only used for plugins
	// that are written in Go.
	Impl Provider

	// AllowNativeManaged opts this client into settings reserved for trusted
	// native configuration. Only set it on a host that protects these fields
	// from generic settings readers and writers. The flag does not authenticate
	// a peer; go-plugin handles transport authentication separately.
	AllowNativeManaged bool
}

// GRPCServer registers the supplied provider on the plugin-owned gRPC server.
func (p *SettingsPlugin) GRPCServer(_ *plugin.GRPCBroker, s *grpc.Server) error {
	settingspb.RegisterSettingsPluginServer(s, &SettingsPluginServer{Impl: p.Impl})
	return nil
}

// GRPCClient wraps the broker-owned connection without taking ownership of its lifetime.
func (p *SettingsPlugin) GRPCClient(
	_ context.Context,
	_ *plugin.GRPCBroker,
	c *grpc.ClientConn,
) (any, error) {
	return &Client{client: settingspb.NewSettingsPluginClient(c), allowNativeManaged: p.AllowNativeManaged}, nil
}
