package hostgraph

import (
	"context"
	"errors"
	"time"
)

// Service is the graph of the host, as one plugin process reads it. The host implements it and the SDK serves it
// ([RegisterServer]); a plugin reaches it through the process-scoped [Binding], which implements it over the callback
// connection the host opened, or through a double (hostgraphtest).
//
// Every method is a read: nothing a plugin does through it changes the graph or the host. Every request is checked
// against the bounds of this package before it is sent, and again by the host.
type Service interface {
	// Info says whether the history can be read, and for a named connection whether recording is on for it.
	Info(ctx context.Context, request InfoRequest) (Info, error)
	// Neighbourhood reads the resources around one resource and the edges between them.
	Neighbourhood(ctx context.Context, request NeighbourhoodRequest) (Neighbourhood, error)
	// History reads the versions of one resource, newest first, or counts them.
	History(ctx context.Context, request HistoryRequest) (HistoryResult, error)
	// Changes reads what changed in a window, around one resource or in the populations of some connections.
	Changes(ctx context.Context, request ChangesRequest) (Changes, error)
	// Find reads the resources that match a prefix, a name, labels or a key, or counts the resources of types.
	Find(ctx context.Context, request FindRequest) (Matches, error)
	// Path reads the shortest chain of relationships between two resources.
	Path(ctx context.Context, request PathRequest) (Path, error)
	// Diff reads the net difference around a resource between two instants.
	Diff(ctx context.Context, request DiffRequest) (Changes, error)
	// Explain says whether two resources are related, and how or why not.
	Explain(ctx context.Context, request ExplainRequest) (Explanation, error)
	// Coverage reads since when, and when not, populations of a connection were observed.
	Coverage(ctx context.Context, request CoverageRequest) (CoverageResult, error)
	// Catalog reads what the populations of a connection hold now.
	Catalog(ctx context.Context, request CatalogRequest) (CatalogResult, error)
	// ActionRuns reads the completed attempts of actions that touched resources.
	ActionRuns(ctx context.Context, request ActionRunsRequest) (ActionRunsResult, error)
	// Watch follows the changes of what the request names. The watch lives until ctx ends, [Stream.Close] is called, or
	// the host ends it. A plugin holds at most [MaxWatches] and hears only recorded populations.
	Watch(ctx context.Context, request WatchRequest) (Stream, error)
}

// ErrUnavailable rejects a call made before the host bound the graph service to this process, and after the binding
// was closed. It is not a refusal: the host has not said no. Test for it with errors.Is.
var ErrUnavailable = errors.New("host graph service is unavailable")

// WatchRequest says what a watch follows.
type WatchRequest struct {
	// Connections are the connections to follow, each of them narrowed to some types when it names any. A watch with no
	// root that names none follows every connection the plugin may read. A watch with a root reads the connection of
	// the root, and these name no others.
	Connections []WatchConnection `json:"connections,omitempty"`
	// Root follows the neighbourhood of one resource instead of the whole of the connections.
	Root *WatchRoot `json:"root,omitempty"`
	// Cursor continues a watch that ended: the Cursor of the last [Delta] that was read. The watch then begins where
	// that one left off. It is empty for a watch that begins now, and for one that a restarted plugin takes: a cursor
	// is bound to the process that was given it, and any other is refused with INVALID_REQUEST.
	Cursor string `json:"cursor,omitempty"`
}

// WatchRoot is the neighbourhood of one resource: what the changes of a window around it are, as [ChangesRequest]
// says it.
type WatchRoot struct {
	// Target names the connection and the resource. The resource is required.
	Target Target `json:"target"`
	// Up and Down are how far to follow the edges around the resource.
	Up   int `json:"up,omitempty"`
	Down int `json:"down,omitempty"`
	// Relationships limits the edges followed. Empty follows every relationship.
	Relationships []string `json:"relationships,omitempty"`
}

// ResetCause says why a reader must read again what it follows, and not apply a delta.
// An empty cause means the host gave a reason this SDK does not know. Read again just the same.
type ResetCause string

// The causes of a reset.
const (
	// ResetReach means what the plugin may read of the connections the watch follows changed: a connection began to
	// observe something, stopped, or was refused.
	ResetReach ResetCause = "reach"
	// ResetExpired means history that the reader may hold was deleted, redacted or compacted, or the cursor is from
	// before the history starts. It is also what a reader that did not keep up is told.
	ResetExpired ResetCause = "expired"
	// ResetCleared means a person cleared the history of an environment the watch reads.
	ResetCleared ResetCause = "cleared"
	// ResetRules means the rules that join the history changed.
	ResetRules ResetCause = "rules"
	// ResetOverflow means more populations were committed at once than a notice of the history can name.
	ResetOverflow ResetCause = "overflow"
	// ResetUnavailable means the history became unavailable, or became available again: off, closed, or failed.
	ResetUnavailable ResetCause = "unavailable"
)

// WatchedConnection names a connection a watch follows.
type WatchedConnection struct {
	Plugin     string `json:"plugin"`
	Connection string `json:"connection"`
}

// Reset says that the reader's picture of what it follows may be stale, and that it should read it again: the delta
// holds no changes, and its cursor is where the watch goes on.
type Reset struct {
	Cause ResetCause `json:"cause"`
	// Connections are the connections the watch reads now, the ones to read again.
	Connections []WatchedConnection `json:"connections,omitempty"`
}

// Delta is what changed in what a watch follows since the cursor of the delta before it: at most one page of the
// window. It holds the changes of the resources the plugin may read when it is sent, and of no other. Like the
// changes of a read, those of one kind that share an instant have no order among themselves.
type Delta struct {
	// Cursor is where to read from next: keep the cursor of the last delta to continue the watch later (see
	// [WatchRequest.Cursor]). It is bound to the plugin process: a plugin that restarts watches again without one.
	Cursor string `json:"cursor,omitempty"`
	// More says that the window has another page, which the next delta holds.
	More bool `json:"more,omitempty"`
	// Settled is the instant the answer is complete up to, and the zero time when the history cannot say.
	Settled    time.Time    `json:"settled,omitzero"`
	Coverage   Coverage     `json:"coverage"`
	Truncation Truncation   `json:"truncation"`
	Nodes      []NodeChange `json:"nodes,omitempty"`
	Edges      []EdgeChange `json:"edges,omitempty"`
	Runs       []RunChange  `json:"runs,omitempty"`
	// Reset is set when the reader must read what it follows again. A delta that has it holds no changes.
	Reset *Reset `json:"reset,omitempty"`
}

// Stream is a watch that was taken. Read it with Recv until it returns an error; a reader that does not read does not
// hold the host back, and is told Reset.
type Stream interface {
	// Recv blocks until the next delta, the end of the watch or the end of the context the watch was taken with. It
	// returns io.EOF when the host ended the watch, and the error of the context when the context ended. Any other
	// error ended the watch: take another with the Cursor of the last delta.
	Recv() (Delta, error)
	// Close ends the watch and releases what the host holds for it. It is safe to call more than once, and after Recv
	// returned an error.
	Close() error
}
