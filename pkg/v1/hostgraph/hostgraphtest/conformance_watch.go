package hostgraphtest

import (
	"context"
	"errors"
	"io"
	"strconv"
	"testing"
	"time"

	"google.golang.org/grpc"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostgraph"
)

// WatchDriver supplies the host-side events for [Conform]. Put stages a resource; Commit publishes staged changes
// and returns their instant. Reset invalidates the watched picture. Retire ends the plugin's watches. The driver
// must operate on the same host as the gRPC connection, without waiting for readers to consume their deltas.
type WatchDriver interface {
	Put(Resource)
	Commit() time.Time
	Reset(hostgraph.ResetCause)
	Retire()
}

// Bound the producer too: a blocked commit or retirement is a failure, not an unbounded wait in a host test.
func drive(ctx context.Context, t testing.TB, action func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		action()
	}()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatalf("hostgraphtest: a watch held up the host: %v", ctx.Err())
	}
}

func take(ctx context.Context, t testing.TB, graph *hostgraph.Client, request hostgraph.WatchRequest) hostgraph.Stream {
	t.Helper()
	// The SDK waits for the acceptance header. No event is produced until it arrives.
	stream, err := graph.Watch(ctx, request)
	if err != nil {
		t.Fatalf("hostgraphtest: watch was not accepted: %v", err)
	}
	return stream
}

func watchedChange(t testing.TB, stream hostgraph.Stream, name string) string {
	t.Helper()
	delta, err := stream.Recv()
	if err != nil || delta.Reset != nil || delta.Cursor == "" || len(delta.Nodes) != 1 ||
		delta.Nodes[0].Resource.Reference == nil || delta.Nodes[0].Resource.Reference.Address.ID != name ||
		len(delta.Edges)+len(delta.Runs) != 0 {
		t.Fatalf("hostgraphtest: expected the change of %s and a cursor; got %+v, %v", name, delta, err)
	}
	return delta.Cursor
}

func conformWatches(t testing.TB, conn grpc.ClientConnInterface, driver WatchDriver) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), conformanceTimeout)
	defer cancel()
	graph := hostgraph.NewClient(conn)
	refused, err := graph.Watch(ctx, hostgraph.WatchRequest{Connections: []hostgraph.WatchConnection{{
		PluginID: "another", Connection: Connection,
	}}})
	if refused != nil || resourcev2.ErrorCode(err) != "FORBIDDEN" {
		t.Fatalf("hostgraphtest: expected FORBIDDEN before the watch header, got %v", err)
	}
	request := hostgraph.WatchRequest{Connections: []hostgraph.WatchConnection{{
		Connection: Connection, Types: []string{widgetType},
	}}}
	publish := func(name string) {
		drive(ctx, t, func() {
			driver.Put(Resource{Ref: Ref{Connection: Connection, Type: widgetType, Name: name}})
			driver.Commit()
		})
	}
	first := take(ctx, t, graph, request)
	const before, after = "before-resume", "after-resume"
	publish(before)
	cursor := watchedChange(t, first, before)
	if err = first.Close(); err != nil {
		t.Fatalf("hostgraphtest: close: %v", err)
	}
	publish(after)
	resuming, stop := context.WithCancel(ctx)
	defer stop()
	resume := request
	resume.Cursor = cursor
	continued := take(resuming, t, graph, resume)
	watchedChange(t, continued, after)
	drive(ctx, t, func() { driver.Reset(hostgraph.ResetExpired) })
	delta, err := continued.Recv()
	if err != nil || delta.Reset == nil || delta.Reset.Cause != hostgraph.ResetExpired || delta.Cursor == "" ||
		len(delta.Nodes)+len(delta.Edges)+len(delta.Runs) != 0 {
		t.Fatalf("hostgraphtest: expected a reset alone with a cursor; got %+v, %v", delta, err)
	}
	stop()
	if _, err = continued.Recv(); !errors.Is(err, context.Canceled) {
		t.Fatalf("hostgraphtest: expected cancellation, got %v", err)
	}
	checkSlowReader(ctx, t, graph, request, driver)
	last := take(ctx, t, graph, request)
	drive(ctx, t, driver.Retire)
	if _, err = last.Recv(); !errors.Is(err, io.EOF) {
		t.Fatalf("hostgraphtest: expected EOF on retirement, got %v", err)
	}
}

func checkSlowReader(
	ctx context.Context, t testing.TB, graph *hostgraph.Client, request hostgraph.WatchRequest, driver WatchDriver,
) {
	t.Helper()
	slow := take(ctx, t, graph, request)
	defer slow.Close()
	// Leave a stream unread while the host publishes more than a transport window. Do not pin a host's queue
	// size: it may coalesce or reset. A new reader must still receive the next change without draining the first.
	const commits, perCommit = 40, 16
	drive(ctx, t, func() {
		for i := range commits {
			for j := range perCommit {
				name := "unread-" + strconv.Itoa(i*perCommit+j)
				driver.Put(Resource{Ref: Ref{Connection: Connection, Type: widgetType, Name: name}})
			}
			driver.Commit()
		}
	})
	fast := take(ctx, t, graph, request)
	defer fast.Close()
	const next = "after-backlog"
	drive(ctx, t, func() {
		driver.Put(Resource{Ref: Ref{Connection: Connection, Type: widgetType, Name: next}})
		driver.Commit()
	})
	watchedChange(t, fast, next)
}
