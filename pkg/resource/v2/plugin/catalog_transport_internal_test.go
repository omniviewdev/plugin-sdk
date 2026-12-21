package plugin

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

type snapshotProvider struct {
	current      atomic.Pointer[resourcev2.Catalog]
	reads        atomic.Int32
	refreshes    atomic.Int32
	failFeatures atomic.Bool
}

func (p *snapshotProvider) ImmutableCatalog(context.Context, resourcev2.CatalogRequest) (*resourcev2.Catalog, error) {
	p.reads.Add(1)
	if c := p.current.Load(); c != nil {
		return c, nil
	}
	return nil, resourcev2.NewError("UNAVAILABLE", "disconnected")
}

func (p *snapshotProvider) Catalog(ctx context.Context, in resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
	if in.Refresh {
		p.refreshes.Add(1)
	}
	c, err := p.ImmutableCatalog(ctx, in)
	if err != nil {
		return resourcev2.Catalog{}, err
	}
	return *c, nil
}

func (p *snapshotProvider) Features(context.Context) (resourcev2.FeatureSet, error) {
	if p.failFeatures.Load() {
		return resourcev2.FeatureSet{}, resourcev2.NewError("UNAVAILABLE", "features unavailable")
	}
	return resourcev2.FeatureSet{}, nil
}

func snapshotFixture(n int) *snapshotProvider {
	p := &snapshotProvider{}
	catalog, _ := (&qualifiedProvider{allowed: true}).Catalog(context.Background(), resourcev2.CatalogRequest{})
	typ := catalog.Types[0]
	typ.QueryDimensions = []resourcev2.Dimension{{Name: "namespace"}, {Name: "name"}}
	scope := resourcev2.QueryScope{
		{Dimension: "namespace", Match: resourcev2.ScopeAny},
		{Dimension: "name", Match: resourcev2.ScopeAny},
	}
	typ.Capabilities = nil
	for _, op := range []resourcev2.Operation{
		resourcev2.OperationGet, resourcev2.OperationEnumerate, resourcev2.OperationCreate,
		resourcev2.OperationMutationUpdate, resourcev2.OperationDelete,
	} {
		typ.Capabilities = append(typ.Capabilities, resourcev2.Capability{Operation: op, Scope: scope})
	}
	catalog.Types = make([]resourcev2.ResourceType, n)
	for i := range catalog.Types {
		typ.Type = fmt.Sprintf("apps/v1/type-%d", i)
		catalog.Types[i] = typ
	}
	p.current.Store(&catalog)
	return p
}

func snapshotClient(t testing.TB, p resourcev2.Provider, size *atomic.Int64) (*Client, *grpc.ClientConn) {
	t.Helper()
	server := grpc.NewServer(grpc.UnaryInterceptor(func(
		ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler,
	) (any, error) {
		resp, err := next(ctx, req)
		request, isRequest := req.(*resourcepb.Request)
		response, isResponse := resp.(*resourcepb.Response)
		if err == nil && isRequest && isResponse && request.GetCatalogRequest() != nil {
			size.Store(int64(proto.Size(response)))
		}
		return resp, err
	}))
	RegisterServer(server, p)
	conn := pipe(t, server)
	return NewClient(conn), conn
}

func TestCatalogConfirmation(t *testing.T) {
	ctx := t.Context()
	p := snapshotFixture(3)
	var size atomic.Int64
	client, conn := snapshotClient(t, p, &size)
	in := resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: "one"}}
	read := func(wantFull bool) resourcev2.Catalog {
		t.Helper()
		got, err := client.Catalog(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		if (size.Load() > 2) != wantFull {
			t.Fatalf("full=%v, response bytes=%d", wantFull, size.Load())
		}
		return got
	}
	first := read(true)
	original := first.Types[0].Capabilities[0].Scope[0].Dimension
	first.Types[0].Capabilities[0].Scope[0].Dimension = "edited"
	if got := read(false); got.Types[0].Capabilities[0].Scope[0].Dimension != original || p.reads.Load() != 2 {
		t.Fatal("confirmation reused caller storage or skipped live admission")
	}
	p.failFeatures.Store(true)
	if _, err := client.Catalog(ctx, in); resourcev2.ErrorCode(err) != "UNAVAILABLE" {
		t.Fatalf("feature failure: %v", err)
	}
	p.failFeatures.Store(false)
	changed := snapshotFixture(1).current.Load()
	p.current.Store(changed) // Same provider and revision, different declarations.
	if got := read(true); len(got.Types) != 1 {
		t.Fatal("stale same-revision catalog")
	}
	in.Route.Connection = "two"
	read(true)
	read(false)
	in.Refresh = true
	read(true)
	if p.refreshes.Load() != 1 {
		t.Fatal("refresh did not reach provider")
	}
	in.Refresh = false
	// A pre-extension host gets a full frame even after a newer one primed the server.
	request, _ := resourcev2.ToProtoCatalogRequest(in)
	var reply resourcepb.Response
	err := conn.Invoke(ctx, resourcepb.ResourceProvider_Call_FullMethodName, &resourcepb.Request{
		Version:   contract.ResourceWire,
		Operation: &resourcepb.Request_CatalogRequest{CatalogRequest: request},
	}, &reply)
	if err != nil || reply.GetCatalog() == nil {
		t.Fatalf("legacy response: %v", err)
	}
	p.current.Store(nil)
	if _, err = client.Catalog(ctx, in); resourcev2.ErrorCode(err) != "UNAVAILABLE" {
		t.Fatalf("disconnected: %v", err)
	}
}

func TestSourceCatalogSelectsCurrentDescriptor(t *testing.T) {
	p := snapshotFixture(3)
	client, _ := snapshotClient(t, p, new(atomic.Int64))
	target := resourcev2.ReadTarget{Route: testGet().Route, Type: "apps/v1/type-2"}
	in := resourcev2.CatalogRequest{Route: target.Route}
	first, err := client.Catalog(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	first.Types[2].Representations[0].ID = "edited"
	got, err := sourceCatalog(t.Context(), client, target)
	if err != nil || len(got.Types) != 1 || got.Types[0].Type != target.Type ||
		got.Types[0].Representations[0].ID != "document" {
		t.Fatalf("selected catalog: %+v, %v", got, err)
	}
	p.current.Store(snapshotFixture(1).current.Load())
	got, err = sourceCatalog(t.Context(), client, target)
	if err != nil || len(got.Types) != 0 {
		t.Fatalf("removed type: %+v, %v", got, err)
	}
}

func TestCatalogConfirmationConcurrentRoutes(t *testing.T) {
	p := snapshotFixture(2)
	client, _ := snapshotClient(t, p, new(atomic.Int64))
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			in := resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: strconv.Itoa(i % 2)}}
			for range 8 {
				got, err := client.Catalog(t.Context(), in)
				if err != nil || got.Types[0].Type != "apps/v1/type-0" {
					t.Errorf("concurrent catalog: %v", err)
					return
				}
				got.Types[0].Type = "edited"
			}
		})
	}
	wg.Wait()
}

func TestCatalogConfirmationRejectsUnmatchedResponse(t *testing.T) {
	p := snapshotFixture(1)
	server := grpc.NewServer(grpc.UnaryInterceptor(func(
		ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler,
	) (any, error) {
		if p.reads.Load() > 0 {
			if err := grpc.SetHeader(ctx, metadata.Pairs(catalogSnapshotKey, "different")); err != nil {
				return nil, err
			}
			return &resourcepb.Response{Version: contract.ResourceWire}, nil
		}
		return next(ctx, req)
	}))
	RegisterServer(server, p)
	client := NewClient(pipe(t, server))
	in := resourcev2.CatalogRequest{Route: testGet().Route}
	if _, err := client.Catalog(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Catalog(t.Context(), in); err == nil {
		t.Fatal("accepted unrelated confirmation")
	}
}

func BenchmarkCatalogTransport(b *testing.B) {
	for _, mode := range []string{"full", "confirmed"} {
		b.Run(mode, func(b *testing.B) {
			var p resourcev2.Provider = snapshotFixture(150)
			if mode == "full" {
				p = struct{ resourcev2.Provider }{p}
			}
			var size atomic.Int64
			client, _ := snapshotClient(b, p, &size)
			in := resourcev2.CatalogRequest{Route: testGet().Route}
			if _, err := client.Catalog(b.Context(), in); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				if _, err := client.Catalog(b.Context(), in); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(size.Load()), "response-B/op")
		})
	}
}
