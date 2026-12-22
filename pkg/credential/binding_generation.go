package credential

import (
	"context"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/stats"

	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// A host installs one observer on one go-plugin client before dialing. The
// plugin installs its own on the new callback ClientConn. Exactly one TagConn
// can own the proof. Duplication, reuse or reconnection invalidates that
// original signal forever; readiness of a replacement cannot reauthorize it.
type dialObserver struct {
	mu    sync.Mutex
	first context.Context
	end   context.CancelFunc
}

type dialObserverKey struct{}

func (o *dialObserver) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.first == nil {
		o.first, o.end = context.WithCancel(ctx)
	} else {
		o.end()
	}
	return ctx
}

func (o *dialObserver) HandleConn(_ context.Context, event stats.ConnStats) {
	if _, ended := event.(*stats.ConnEnd); ended {
		o.mu.Lock()
		o.end()
		o.mu.Unlock()
	}
}

func (o *dialObserver) TagRPC(ctx context.Context, method *stats.RPCTagInfo) context.Context {
	if method.FullMethodName != pb.CredentialBinding_Bind_FullMethodName {
		return ctx
	}
	// PerRPCCredentials receives this tag from the actual dialing stack. A
	// different plugin instance's observer, or ambiguous options, is not proof.
	if ctx.Value(dialObserverKey{}) != nil {
		o = nil
	}
	return context.WithValue(ctx, dialObserverKey{}, o)
}

func (*dialObserver) HandleRPC(context.Context, stats.RPCStats) {}

func (o *dialObserver) original() context.Context {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.first
}

// Each endpoint owns one of these for the single bind attempt. Protected
// operations capture the pointer, never a snapshot of a reusable ready bit.
// Publish it only after observing both proven transports.
type bindGeneration struct {
	mu       sync.Mutex
	lifetime context.Context
	cancel   context.CancelFunc

	incoming, outgoing context.Context
	conn               *grpc.ClientConn
}

func newBindGeneration(parent context.Context) *bindGeneration {
	ctx, cancel := context.WithCancel(parent)
	return &bindGeneration{lifetime: ctx, cancel: cancel}
}

// connState is the part of a ClientConn that publication consults.
type connState interface {
	GetState() connectivity.State
	WaitForStateChange(ctx context.Context, from connectivity.State) bool
}

// awaitReady waits while conn still says Connecting, until this observer's
// original socket ends or ctx expires. A ClientConn installs its ready picker
// before it publishes the ready state, so an RPC (the proof on the plugin's
// side, Bind on the host's) can finish while GetState still says Connecting.
// Every other state is returned from at once: Idle, TransientFailure and
// Shutdown say that the connection is lost, even while the original socket is
// still open, as after a graceful GOAWAY. Ending the wait with the original
// socket makes a transport lost in that window fail at once too, instead of at
// the bind deadline. The wait is not an admission: observe still refuses an
// ended socket and any state other than Ready. It starts no goroutine that
// outlives it and holds no lock.
func (o *dialObserver) awaitReady(ctx context.Context, conn connState) {
	original := o.original()
	if original == nil {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(original, cancel)()
	for conn.GetState() == connectivity.Connecting {
		if original.Err() != nil || !conn.WaitForStateChange(ctx, connectivity.Connecting) {
			return
		}
	}
}

// observe requires durable end signals from the original sockets. Reading
// their state again at admission closes the scheduling gap between a transport
// ending and the watcher running. ClientConn readiness is only an additional
// synchronous veto; a transition back to Ready cannot revive either signal.
func (g *bindGeneration) observe(incoming, outgoing context.Context, conn *grpc.ClientConn) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if incoming == nil || outgoing == nil || conn == nil || g.conn != nil || g.lifetime.Err() != nil {
		g.cancel()
		return false
	}
	g.incoming, g.outgoing, g.conn = incoming, outgoing, conn
	if !g.liveLocked() {
		return false
	}
	go func() {
		select {
		case <-incoming.Done():
		case <-outgoing.Done():
		case <-g.lifetime.Done():
			return
		}
		g.retire()
	}()
	return true
}

func (g *bindGeneration) liveLocked() bool {
	if g.lifetime.Err() != nil || g.incoming == nil || g.outgoing == nil {
		return false
	}
	if g.incoming.Err() != nil || g.outgoing.Err() != nil || g.conn != nil && g.conn.GetState() != connectivity.Ready {
		g.cancel()
		return false
	}
	return true
}

func (g *bindGeneration) check() error { return g.result(nil, nil) }

// Final publication checks run with the bind locked, after all potentially
// blocking work. verify may inspect only local SDK facts; never call user code.
func (g *bindGeneration) result(err error, verify func() error) error {
	if g == nil {
		return classError(codes.Unauthenticated)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.liveLocked() {
		return classError(codes.Unauthenticated)
	}
	if err == nil && verify != nil {
		return verify()
	}
	return err
}

// commit orders short local publication against retirement. No native work,
// transport call, or acquisition of an enclosing binding lock belongs here.
func (g *bindGeneration) commit(publish func()) error {
	return g.result(nil, func() error {
		publish()
		return nil
	})
}

func (g *bindGeneration) retire() {
	g.mu.Lock()
	g.cancel()
	g.incoming, g.outgoing, g.conn = nil, nil, nil
	g.mu.Unlock()
}
