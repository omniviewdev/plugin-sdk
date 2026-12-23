package signalsplugin

import (
	"context"
	"slices"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// stateful is what a *grpc.ClientConn says of the peer that it reaches.
type stateful interface {
	GetState() connectivity.State
	WaitForStateChange(ctx context.Context, from connectivity.State) bool
}

// peer is what a client knows of the peer that its connection reaches now. A connection that is lost may reach another
// plugin when it is made again, so what was known ends with it, and so does what a call that began on it says later.
// A connection that does not say its state is taken to reach one peer for as long as it lives.
type peer struct {
	conn stateful

	mu         sync.Mutex
	ready      bool
	generation uint64
	evaluates  bool
	// watched is closed when the goroutine that watches the connection has returned.
	watched chan struct{}
}

// watch follows the state of the connection until ctx ends or the connection is closed, so that a loss is seen when it
// happens and not only when the client is next called.
func (p *peer) watch(ctx context.Context, conn grpc.ClientConnInterface) {
	p.watched = make(chan struct{})
	p.conn, _ = conn.(stateful)
	if p.conn == nil {
		close(p.watched)
		return
	}
	go func() {
		defer close(p.watched)
		for {
			state := p.conn.GetState()
			p.now()
			if state == connectivity.Shutdown || !p.conn.WaitForStateChange(ctx, state) {
				return
			}
		}
	}()
}

// now returns whether the peer that is reached now has listed an evaluator, and the generation of that peer.
func (p *peer) now() (bool, uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.observeLocked()
	return p.evaluates, p.generation
}

// evaluator notes that a description that was asked of the peer of the generation listed an evaluator.
func (p *peer) evaluator(generation uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.observeLocked()
	if p.generation == generation {
		p.evaluates = true
	}
}

// observeLocked ends what is known when the connection was ready and no longer is.
func (p *peer) observeLocked() {
	switch {
	case p.conn == nil:
	case p.conn.GetState() == connectivity.Ready:
		p.ready = true
	case p.ready:
		p.ready, p.evaluates = false, false
		p.generation++
	}
}

// forAnEvaluator reports whether the request holds a member that only a peer that evaluates reads.
func forAnEvaluator(r *signals.QueryRequest) bool {
	hasUnit := func(recipe signals.Recipe) bool { return recipe.Unit != "" }
	return r.Datasource != "" || slices.ContainsFunc(r.Recipes, hasUnit)
}

// withoutUnits returns a copy of the recipes with no unit, and leaves the caller's as they are.
func withoutUnits(recipes []signals.Recipe) []signals.Recipe {
	out := slices.Clone(recipes)
	for i := range out {
		out[i].Unit = ""
	}
	return out
}
