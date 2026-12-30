package plugin

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials/insecure"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

type cutWriter struct {
	mu    sync.Mutex
	calls map[string]int
}

func (*cutWriter) Catalog(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
	return resourcev2.Catalog{Provider: "p", Revision: "1", Coverage: resourcev2.Coverage{Kind: "complete"}}, nil
}

func (*cutWriter) Features(context.Context) (resourcev2.FeatureSet, error) {
	return resourcev2.FeatureSet{Traits: []resourcev2.Feature{resourcev2.FeatureWrites}}, nil
}

func (w *cutWriter) Write(_ context.Context, in resourcev2.WriteRequest) (resourcev2.RunAnswer, error) {
	w.mu.Lock()
	w.calls[in.RunID]++
	w.mu.Unlock()
	time.Sleep(time.Duration(rand.IntN(2000)) * time.Microsecond)
	return resourcev2.RunAnswer{
		Report: new(resourcev2.Going(resourcev2.Handle{Format: 1, Data: []byte("x")}, resourcev2.RunStatus{})),
	}, nil
}

func (*cutWriter) ObserveRun(context.Context, resourcev2.RunRef) resourcev2.RunAnswer {
	return resourcev2.RunAnswer{}
}

// The connection is cut at a random time inside a begin, a thousand times. gRPC dials again. It must not begin again.
func TestCutConnectionsNeverBeginTwice(t *testing.T) {
	writer := &cutWriter{calls: map[string]int{}}
	server := grpc.NewServer(ServerOptions()...)
	RegisterServer(server, writer)
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = server.Serve(inner) }()
	defer server.Stop()
	outer, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = outer.Close() })
	var live atomic.Pointer[net.Conn]
	go func() {
		for {
			a, closed := outer.Accept()
			if closed != nil {
				return
			}
			b, _ := net.Dial("tcp", inner.Addr().String())
			live.Store(&a)
			go func() { _, _ = io.Copy(b, a); b.Close() }()
			go func() { _, _ = io.Copy(a, b); a.Close() }()
		}
	}()
	conn, err := grpc.NewClient(outer.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer conn.Close()
	c := NewClient(conn)
	_, err = c.Features(t.Context())
	require.NoError(t, err)
	ctx := resourcev2.WithCatalogRevision(t.Context(), "1")
	answered, lied, unknown, refused := 0, 0, 0, 0
	for i := range 1000 {
		id := fmt.Sprint("r", i)
		for conn.ResetConnectBackoff(); conn.GetState() != connectivity.Ready; time.Sleep(100 * time.Microsecond) {
			conn.Connect()
			conn.ResetConnectBackoff()
		}
		cut := time.AfterFunc(time.Duration(rand.IntN(2500))*time.Microsecond, func() { (*live.Load()).Close() })
		_, failed := c.Write(
			ctx,
			resourcev2.WriteRequest{
				WriteHead: resourcev2.WriteHead{Route: resourcev2.AccessRoute{Connection: "one"}, RunID: id,
					Target: resourcev2.TypeActionTarget{
						Provider:  "p",
						Authority: "h",
						Type:      "t",
						Scope:     resourcev2.QueryScope{},
					}},
			},
		)
		cut.Stop()
		switch {
		case failed == nil:
			answered++
		case resourcev2.IsWriteRefused(failed):
			refused++
			writer.mu.Lock()
			lied += writer.calls[id]
			writer.mu.Unlock()
		default:
			unknown++
		}
	}
	server.Stop()
	writer.mu.Lock() // A handler can still be at work after its connection was cut.
	defer writer.mu.Unlock()
	twice, never := 0, 0
	for i := range 1000 {
		switch n := writer.calls[fmt.Sprint("r", i)]; {
		case n > 1:
			twice++
		case n == 0:
			never++
		}
	}
	t.Logf(
		"| answered %d, unknown %d, refused %d | handler asked twice %d, never %d | refused and yet asked %d",
		answered,
		unknown,
		refused,
		twice,
		never,
		lied,
	)
	require.NotEmpty(t, writer.calls)
	require.Zero(t, twice)
	require.Zero(t, lied)
	require.NotZero(t, unknown)
}
