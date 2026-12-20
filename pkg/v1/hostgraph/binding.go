package hostgraph

import (
	"context"
	"sync"

	"google.golang.org/grpc"
)

// Binding is the plugin side of the host graph for one plugin process: it owns the callback connection that the host
// opened, once, and implements [Service] over it. Until the host binds, and after Close, every call returns
// [ErrUnavailable]. The SDK makes one for each plugin; read it with the HostGraph method of sdk.Plugin.
//
// An accepted binding cannot be replaced, even after Close: a process that lost its host graph is retired, not
// rebound, so that the host holds one principal for the process generation.
type Binding struct {
	mu     sync.RWMutex
	conn   *grpc.ClientConn
	client *Client
	bound  bool
}

var _ Service = (*Binding)(nil)

// Bind accepts the host's callback connection. It fails when the connection is nil or a connection was bound before.
func (b *Binding) Bind(conn *grpc.ClientConn) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.bound || conn == nil {
		return ErrUnavailable
	}
	b.conn = conn
	b.client = NewClient(conn)
	b.bound = true
	return nil
}

// Close closes the callback connection. Calls after it return [ErrUnavailable].
func (b *Binding) Close() error {
	b.mu.Lock()
	conn := b.conn
	b.conn, b.client, b.bound = nil, nil, true
	b.mu.Unlock()
	if conn != nil {
		return conn.Close()
	}
	return nil
}

// Bound says whether the host has bound the service and it has not been closed.
func (b *Binding) Bound() bool {
	if b == nil {
		return false
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.client != nil
}

func (b *Binding) service() (*Client, error) {
	if b == nil {
		return nil, ErrUnavailable
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.client == nil {
		return nil, ErrUnavailable
	}
	return b.client, nil
}

// Info implements [Service].
func (b *Binding) Info(ctx context.Context, request InfoRequest) (Info, error) {
	client, err := b.service()
	if err != nil {
		return Info{}, err
	}
	return client.Info(ctx, request)
}

// Neighbourhood implements [Service].
func (b *Binding) Neighbourhood(ctx context.Context, request NeighbourhoodRequest) (Neighbourhood, error) {
	client, err := b.service()
	if err != nil {
		return Neighbourhood{}, err
	}
	return client.Neighbourhood(ctx, request)
}

// History implements [Service].
func (b *Binding) History(ctx context.Context, request HistoryRequest) (HistoryResult, error) {
	client, err := b.service()
	if err != nil {
		return HistoryResult{}, err
	}
	return client.History(ctx, request)
}

// Changes implements [Service].
func (b *Binding) Changes(ctx context.Context, request ChangesRequest) (Changes, error) {
	client, err := b.service()
	if err != nil {
		return Changes{}, err
	}
	return client.Changes(ctx, request)
}

// Find implements [Service].
func (b *Binding) Find(ctx context.Context, request FindRequest) (Matches, error) {
	client, err := b.service()
	if err != nil {
		return Matches{}, err
	}
	return client.Find(ctx, request)
}

// Path implements [Service].
func (b *Binding) Path(ctx context.Context, request PathRequest) (Path, error) {
	client, err := b.service()
	if err != nil {
		return Path{}, err
	}
	return client.Path(ctx, request)
}

// Diff implements [Service].
func (b *Binding) Diff(ctx context.Context, request DiffRequest) (Changes, error) {
	client, err := b.service()
	if err != nil {
		return Changes{}, err
	}
	return client.Diff(ctx, request)
}

// Explain implements [Service].
func (b *Binding) Explain(ctx context.Context, request ExplainRequest) (Explanation, error) {
	client, err := b.service()
	if err != nil {
		return Explanation{}, err
	}
	return client.Explain(ctx, request)
}

// Coverage implements [Service].
func (b *Binding) Coverage(ctx context.Context, request CoverageRequest) (CoverageResult, error) {
	client, err := b.service()
	if err != nil {
		return CoverageResult{}, err
	}
	return client.Coverage(ctx, request)
}

// Catalog implements [Service].
func (b *Binding) Catalog(ctx context.Context, request CatalogRequest) (CatalogResult, error) {
	client, err := b.service()
	if err != nil {
		return CatalogResult{}, err
	}
	return client.Catalog(ctx, request)
}

// ActionRuns implements [Service].
func (b *Binding) ActionRuns(ctx context.Context, request ActionRunsRequest) (ActionRunsResult, error) {
	client, err := b.service()
	if err != nil {
		return ActionRunsResult{}, err
	}
	return client.ActionRuns(ctx, request)
}

// Watch implements [Service].
func (b *Binding) Watch(ctx context.Context, request WatchRequest) (Stream, error) {
	client, err := b.service()
	if err != nil {
		return nil, err
	}
	return client.Watch(ctx, request)
}
