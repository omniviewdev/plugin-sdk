package logsv2

import (
	"context"

	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

// Provider is what a log plugin serves and what the host calls: the manager in a plugin
// process, the client in the host.
type Provider interface {
	// GetSupportedResources lists every resource kind with its dimensions, limit ceiling and
	// options.
	GetSupportedResources(ctx *types.PluginContext) ([]ResourceInfo, error)
	// CreateSession opens a session. It returns once the catalog of the session's origin has
	// been listed, with a snapshot that carries the summary and the sources. The session
	// outlives the call. The output of the session can reach the host on the stream before the
	// call returns, so a host that wants it from the first frame sets CreateSessionOptions.SessionID
	// and registers it before it calls.
	CreateSession(ctx *types.PluginContext, opts CreateSessionOptions) (*Session, error)
	// UpdateSelection replaces the selection, and the limit unless it is zero. It returns the
	// applied revision and never waits on output. The zero selection selects nothing: it
	// deselects every source.
	UpdateSelection(
		ctx *types.PluginContext, sessionID string, selection SourceSelection, limit int32,
	) (SelectionResult, error)
	// ListSources pages the catalog of a session.
	ListSources(ctx *types.PluginContext, sessionID string, req ListSourcesRequest) (*SourcePage, error)
	// ListFacetValues pages the values of one dimension of a session's catalog.
	ListFacetValues(ctx *types.PluginContext, sessionID string, req FacetValuesRequest) (*FacetValuePage, error)
	// GetSession returns a snapshot of a session.
	GetSession(ctx *types.PluginContext, sessionID string) (*Session, error)
	// ListSessions returns snapshots of every session, without their sources: the list is not
	// paged. GetSession gives the sources of one session, and ListSources pages them.
	ListSessions(ctx *types.PluginContext) ([]*Session, error)
	// CloseSession ends a session and releases everything it holds.
	CloseSession(ctx *types.PluginContext, sessionID string) error
	// Stream carries the lines and events of every session until ctx ends or in closes; either
	// closes every session. Closing the input is the end of the stream; a StreamInput with the
	// close command closes one session without waiting for it. A provider has one stream: a
	// second Stream while one is open is refused with the class CONFLICT, and a host that wants
	// another opens it once the first has ended.
	Stream(ctx context.Context, in <-chan StreamInput) (<-chan StreamOutput, error)
}
