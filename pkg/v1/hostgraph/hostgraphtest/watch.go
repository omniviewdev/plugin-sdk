package hostgraphtest

import (
	"context"
	"slices"
	"strconv"
	"sync"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostgraph"
)

// Watch implements [hostgraph.Service]. A watch reads a delta after each commit that touched what it follows. A watch
// that names a cursor reads first what the commits after it changed.
func (h *Host) Watch(ctx context.Context, request hostgraph.WatchRequest) (hostgraph.Stream, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.retired {
		return nil, resourcev2.NewError("UNAVAILABLE", "The host graph service is retired.")
	}
	watch := &watchStream{host: h, request: request, wake: make(chan struct{}, 1)}
	watch.ctx, watch.cancel = context.WithCancel(ctx)
	if request.Root != nil {
		root, err := h.target(request.Root.Target)
		if err != nil {
			watch.cancel()
			return nil, err
		}
		watch.root = &root
	}
	for _, named := range request.Connections {
		if err := h.connection(named.PluginID, named.Connection); err != nil {
			watch.cancel()
			return nil, err
		}
	}
	if request.Cursor != "" {
		after, err := strconv.Atoi(request.Cursor)
		if err != nil || after < 0 || after > h.seq {
			watch.cancel()
			return nil, invalidRequest("A cursor is the text a delta gave.")
		}
		watch.replay(h.log, after)
	}
	h.watches[watch] = struct{}{}
	return watch, nil
}

type watchStream struct {
	host    *Host
	request hostgraph.WatchRequest
	root    *Ref
	ctx     context.Context //nolint:containedctx // The watch ends with the context it was taken with.
	cancel  context.CancelFunc
	mu      sync.Mutex
	queue   []hostgraph.Delta
	wake    chan struct{}
	err     error
}

// follows says whether the watch follows a connection.
func (w *watchStream) follows(connection string) bool {
	if w.root != nil {
		return w.root.Connection == connection
	}
	return connectionScope(w.request.Connections)(Ref{Connection: connection})
}

// feed turns the entries of a commit into the delta of the watch, when they touch what it follows. The host holds its
// lock.
func (w *watchStream) feed(entries []change, pre, post map[string]Ref) {
	selects, depths := w.scope(entries[0].at, pre, post)
	var delta hostgraph.Delta
	for i := range entries {
		logged := &entries[i]
		if !slices.ContainsFunc(logged.refs, selects) {
			continue
		}
		if logged.node != nil {
			node := *logged.node
			node.Depth = depths[logged.refs[0].key()]
			delta.Nodes = append(delta.Nodes, node)
		} else {
			link := *logged.edge
			link.Depth = min(depths[logged.refs[0].key()], depths[logged.refs[1].key()])
			delta.Edges = append(delta.Edges, link)
		}
	}
	if len(delta.Nodes)+len(delta.Edges) == 0 {
		return
	}
	delta.Cursor, delta.Settled = strconv.Itoa(w.host.seq), entries[0].at
	w.push(delta)
}

// scope says which resources a commit touches for the watch: those of its connections, or those of the neighbourhood
// of its root before or after the commit.
func (w *watchStream) scope(at time.Time, _, _ map[string]Ref) (scope, map[string]int) {
	if w.root == nil {
		return connectionScope(w.request.Connections), nil
	}
	depths := map[string]int{}
	for _, instant := range []time.Time{at.Add(-Tick), at} {
		walked := w.host.walk(
			*w.root,
			instant,
			w.request.Root.Up,
			w.request.Root.Down,
			w.request.Root.Relationships,
			hostgraph.MaxNeighbourhoodNodes,
		)
		for key, depth := range walked.depth {
			if held, seen := depths[key]; !seen || abs(depth) < abs(held) {
				depths[key] = depth
			}
		}
	}
	return func(ref Ref) bool { _, within := depths[ref.key()]; return within }, depths
}

// replay queues what the commits after a cursor changed, as one delta.
func (w *watchStream) replay(log []change, after int) {
	var missed []change
	for _, logged := range log {
		if logged.seq > after {
			missed = append(missed, logged)
		}
	}
	if len(missed) != 0 {
		w.feed(missed, nil, nil)
	}
}

func (w *watchStream) push(delta hostgraph.Delta) {
	w.mu.Lock()
	w.queue = append(w.queue, delta)
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// end ends the watch: Recv returns the queued deltas, and then err.
func (w *watchStream) end(err error) {
	w.mu.Lock()
	if w.err == nil {
		w.err = err
	}
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Recv implements [hostgraph.Stream].
func (w *watchStream) Recv() (hostgraph.Delta, error) {
	for {
		w.mu.Lock()
		if len(w.queue) != 0 {
			delta := w.queue[0]
			w.queue = w.queue[1:]
			w.mu.Unlock()
			return delta, nil
		}
		err := w.err
		w.mu.Unlock()
		if err != nil {
			return hostgraph.Delta{}, err
		}
		select {
		case <-w.wake:
		case <-w.ctx.Done():
			return hostgraph.Delta{}, w.ctx.Err()
		}
	}
}

// Close implements [hostgraph.Stream].
func (w *watchStream) Close() error {
	w.cancel()
	w.host.mu.Lock()
	delete(w.host.watches, w)
	w.host.mu.Unlock()
	return nil
}
