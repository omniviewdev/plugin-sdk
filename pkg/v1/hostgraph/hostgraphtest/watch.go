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
	if len(h.watches) >= hostgraph.MaxWatches {
		return nil, resourcev2.NewError("RESOURCE_LIMIT", "The plugin has too many graph watches.")
	}
	selected, err := h.connectionsScope(request.Connections)
	if err != nil {
		return nil, err
	}
	watch := &watchStream{host: h, request: request, selected: selected, wake: make(chan struct{}, 1)}
	if request.Root != nil {
		root, resolveErr := h.resolve(request.Root.Target)
		if resolveErr != nil {
			return nil, resolveErr
		}
		if h.stale(root, h.now) {
			return nil, notFound()
		}
		watch.root = &root
	}
	after := h.seq
	if request.Cursor != "" {
		after, err = strconv.Atoi(request.Cursor)
		if err != nil || after < 0 || after > h.seq {
			return nil, invalidRequest("A cursor is the text a delta gave.")
		}
	}
	watch.ctx, watch.cancel = context.WithCancel(ctx)
	h.watches[watch] = struct{}{}
	context.AfterFunc(watch.ctx, watch.release)
	if after < h.seq {
		watch.replay(h.log, after)
	}
	return watch, nil
}

type watchStream struct {
	host     *Host
	request  hostgraph.WatchRequest
	selected changeScope
	root     *object
	ctx      context.Context //nolint:containedctx // The watch ends with the context it was taken with.
	cancel   context.CancelFunc
	mu       sync.Mutex
	queue    []hostgraph.Delta
	wake     chan struct{}
	err      error
}

func (w *watchStream) follows(connection string) bool {
	if w.root != nil {
		return w.root.ref.Connection == connection && w.host.recorded(w.root.ref)
	}
	if !w.host.recorded(Ref{Connection: connection}) {
		return false
	}
	recorded := func(kind string) bool {
		return w.host.recorded(Ref{Connection: connection, Type: kind})
	}
	for _, named := range w.request.Connections {
		if named.Connection == connection && (len(named.Types) == 0 || slices.ContainsFunc(named.Types, recorded)) {
			return true
		}
	}
	return len(w.request.Connections) == 0
}

// feed receives one nonempty commit, under the host lock. Replay uses the same admission and the same
// neighbourhoods at the commit boundary, not the membership of the most recent commit.
func (w *watchStream) feed(entries []change) {
	first := &entries[0]
	selected := w.selected
	if w.root != nil {
		if !w.host.recorded(w.root.ref) {
			return
		}
		if w.host.stale(*w.root, first.at) {
			delete(w.host.watches, w)
			w.end(notFound())
			return
		}
		root := w.request.Root
		previous := first.at.Add(-time.Microsecond)
		selected = w.host.around(w.root.ref, previous, first.at, root.Up, root.Down, root.Relationships)
	}
	var changes hostgraph.Changes
	for i := range entries {
		if selected.admits(&entries[i], true) {
			w.host.project(&changes, &entries[i], selected)
		}
	}
	if len(changes.Nodes)+len(changes.Edges)+len(changes.Runs) == 0 {
		return
	}
	delta := hostgraph.Delta{
		Cursor: strconv.Itoa(first.seq), Settled: first.at, Nodes: changes.Nodes, Edges: changes.Edges,
	}
	for i := range changes.Runs {
		delta.Runs = append(delta.Runs, changes.Runs[i].RunChange)
	}
	if changes.RunTruncation != nil {
		delta.Truncation = *changes.RunTruncation
	}
	w.push(delta)
}

func (w *watchStream) replay(log []change, after int) {
	for len(log) > 0 && log[0].seq <= after {
		log = log[1:]
	}
	for len(log) > 0 {
		end := 1
		for end < len(log) && log[end].seq == log[0].seq {
			end++
		}
		w.feed(log[:end])
		if _, active := w.host.watches[w]; !active {
			return
		}
		log = log[end:]
	}
}

// A slow reader must not stall a commit. A reset replaces the entire lost prefix, including the current delta.
func (w *watchStream) push(delta hostgraph.Delta) {
	const backlog = 16
	w.mu.Lock()
	if len(w.queue) >= backlog {
		w.queue = nil
		delta = hostgraph.Delta{
			Cursor: delta.Cursor, Settled: delta.Settled,
			Reset: &hostgraph.Reset{Cause: hostgraph.ResetExpired, Connections: w.host.watched(w)},
		}
	}
	w.queue = append(w.queue, delta)
	w.mu.Unlock()
	w.signal()
}

func (w *watchStream) signal() {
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
	w.signal()
}

// Recv implements [hostgraph.Stream].
func (w *watchStream) Recv() (hostgraph.Delta, error) {
	for {
		if err := w.ctx.Err(); err != nil {
			return hostgraph.Delta{}, err
		}
		w.mu.Lock()
		if len(w.queue) != 0 {
			delta := w.queue[0]
			w.queue[0] = hostgraph.Delta{}
			w.queue = w.queue[1:]
			w.mu.Unlock()
			return delta, nil
		}
		err := w.err
		w.mu.Unlock()
		if err != nil {
			w.cancel()
			return hostgraph.Delta{}, err
		}
		select {
		case <-w.wake:
		case <-w.ctx.Done():
			return hostgraph.Delta{}, w.ctx.Err()
		}
	}
}

func (w *watchStream) release() {
	w.host.mu.Lock()
	delete(w.host.watches, w)
	w.host.mu.Unlock()
}

// Close implements [hostgraph.Stream].
func (w *watchStream) Close() error {
	w.cancel()
	w.release()
	return nil
}
