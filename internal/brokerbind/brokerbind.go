// Package brokerbind lets one callback at a time be bound over a go-plugin broker.
//
// The broker hands a connection that the plugin opens to whichever of the host's waiting receivers runs first, so two
// binds on their way at once can be crossed. A broker serves every client of its plugin process, lifecycle and
// credentials alike: the one slot is the broker's, not a client's.
package brokerbind

import (
	"context"
	"sync"
)

type gate struct {
	slot  chan struct{}
	users int
}

// The slots are the process's: the packages that bind over one broker know nothing of each other.
var (
	mu    sync.Mutex        //nolint:gochecknoglobals // Guards gates.
	gates = map[any]*gate{} //nolint:gochecknoglobals // One slot for each broker that a bind holds or waits for.
)

// Lock takes the broker's slot, waiting for it no longer than ctx lives, and returns what gives it back.
func Lock(ctx context.Context, broker any) (func(), error) {
	mu.Lock()
	g := gates[broker]
	if g == nil {
		g = &gate{slot: make(chan struct{}, 1)}
		gates[broker] = g
	}
	g.users++
	mu.Unlock()
	leave := func() {
		mu.Lock()
		defer mu.Unlock()
		// Nothing of a broker is kept once no bind holds or waits for its slot.
		if g.users--; g.users == 0 {
			delete(gates, broker)
		}
	}
	give := func() {
		<-g.slot
		leave()
	}
	// A free slot is taken whatever the context says: what the caller does next is bounded by it. A wait ends with it.
	select {
	case g.slot <- struct{}{}:
		return give, nil
	default:
	}
	select {
	case g.slot <- struct{}{}:
		return give, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}

// Users is how many binds hold or wait for the broker's slot.
func Users(broker any) int {
	mu.Lock()
	defer mu.Unlock()
	if g := gates[broker]; g != nil {
		return g.users
	}
	return 0
}
