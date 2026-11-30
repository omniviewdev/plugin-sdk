// Package channel observes transport lifetimes for the credential binding.
package channel

import (
	"context"

	"google.golang.org/grpc/stats"
)

// ConnectionObserver attaches an irrevocable end signal to each gRPC server
// transport. RPCs inherit the tag from their own connection, not from a map
// keyed by an address, a certificate, or the current ClientConn state.
// It does not inspect, extract, or record RPC data.
type ConnectionObserver struct{}

type connectionKey struct{}

type connection struct {
	lifetime context.Context
	end      context.CancelFunc
}

func (ConnectionObserver) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context {
	lifetime, end := context.WithCancel(ctx)
	return context.WithValue(ctx, connectionKey{}, connection{lifetime, end})
}

func (ConnectionObserver) HandleConn(ctx context.Context, event stats.ConnStats) {
	if _, ended := event.(*stats.ConnEnd); ended {
		if c, ok := ctx.Value(connectionKey{}).(connection); ok {
			c.end()
		}
	}
}

func (ConnectionObserver) TagRPC(ctx context.Context, _ *stats.RPCTagInfo) context.Context {
	return ctx
}
func (ConnectionObserver) HandleRPC(context.Context, stats.RPCStats) {}

// ConnectionLifetime returns the lifetime of the socket which received the RPC.
// A server without the credential observer cannot attest such a lifetime.
func ConnectionLifetime(ctx context.Context) context.Context {
	c, _ := ctx.Value(connectionKey{}).(connection)
	return c.lifetime
}
