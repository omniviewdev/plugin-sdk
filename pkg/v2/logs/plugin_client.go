package logsv2

import (
	"context"
	"errors"

	"google.golang.org/grpc"

	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

var errNotImplemented = errors.New("not implemented")

// PluginClient is the client the host uses: a Provider over a connection to a log plugin.
type PluginClient struct{ conn grpc.ClientConnInterface }

var _ Provider = (*PluginClient)(nil)

// NewPluginClient returns a client of the log service on a connection.
func NewPluginClient(conn grpc.ClientConnInterface) *PluginClient { return &PluginClient{conn: conn} }

func (c *PluginClient) GetSupportedResources(*types.PluginContext) ([]ResourceInfo, error) {
	return nil, errNotImplemented
}

func (c *PluginClient) CreateSession(*types.PluginContext, CreateSessionOptions) (*Session, error) {
	return nil, errNotImplemented
}

func (c *PluginClient) UpdateSelection(*types.PluginContext, string, SourceSelection, int32) (SelectionResult, error) {
	return SelectionResult{}, errNotImplemented
}

func (c *PluginClient) ListSources(*types.PluginContext, string, ListSourcesRequest) (*SourcePage, error) {
	return nil, errNotImplemented
}

func (c *PluginClient) ListFacetValues(*types.PluginContext, string, FacetValuesRequest) (*FacetValuePage, error) {
	return nil, errNotImplemented
}

func (c *PluginClient) GetSession(*types.PluginContext, string) (*Session, error) {
	return nil, errNotImplemented
}

func (c *PluginClient) ListSessions(*types.PluginContext) ([]*Session, error) {
	return nil, errNotImplemented
}

func (c *PluginClient) CloseSession(*types.PluginContext, string) error { return errNotImplemented }

func (c *PluginClient) Stream(context.Context, <-chan StreamInput) (<-chan StreamOutput, error) {
	return nil, errNotImplemented
}
