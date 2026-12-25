package lifecycle

import (
	"context"
	"errors"
	"sync"

	"google.golang.org/grpc/stats"
)

// arrival tells when the plugin's connection has reached a callback server.
//
// go-plugin's multiplexed broker hands a stream that the plugin opens to whichever of the host's unblocked listeners
// asks first, not to the one it was dialled for. So a callback is bound only once its connection has arrived, and the
// binds of a process follow one another: then no two dials are on their way at once. The plugin dials as it answers
// the bind, so plugins built with an earlier SDK need no change.
type arrival struct {
	once      sync.Once
	connected chan struct{}
}

func newArrival() *arrival { return &arrival{connected: make(chan struct{})} }

func (a *arrival) TagRPC(ctx context.Context, _ *stats.RPCTagInfo) context.Context { return ctx }

func (a *arrival) HandleRPC(context.Context, stats.RPCStats) {}

func (a *arrival) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context { return ctx }

func (a *arrival) HandleConn(_ context.Context, s stats.ConnStats) {
	if _, ok := s.(*stats.ConnBegin); ok {
		a.once.Do(func() { close(a.connected) })
	}
}

// wait returns once the connection has arrived. It fails when the server ends first (done) or the context does.
func (a *arrival) wait(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-a.connected:
		return nil
	case <-done:
		return errors.New("host callback server stopped before the plugin connected")
	case <-ctx.Done():
		return ctx.Err()
	}
}
