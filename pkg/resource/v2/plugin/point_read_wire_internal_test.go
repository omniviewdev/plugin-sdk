package plugin

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// pointWireType declares a name dimension that selects the ID of a record in a team.
func pointWireType() resourcev2.ResourceType {
	scope := resourcev2.QueryScope{
		{Dimension: "team", Match: resourcev2.ScopeAny},
		{Dimension: "name", Match: resourcev2.ScopeAny},
	}
	return resourcev2.ResourceType{
		Type:               "opaque/type",
		IdentityDimensions: []resourcev2.Dimension{{Name: "team"}},
		QueryDimensions:    []resourcev2.Dimension{{Name: "team"}, {Name: "name", SelectsID: true}},
		Representations:    []resourcev2.Representation{testRepresentation()},
		Capabilities: []resourcev2.Capability{
			{Operation: resourcev2.OperationGet, Scope: scope},
			{Operation: resourcev2.OperationEnumerate, Scope: scope},
			{Operation: resourcev2.OperationSourceUpdates, Scope: scope, Guarantee: resourcev2.ContinuityBestEffort},
		},
	}
}

func pointWireAddress(id string) resourcev2.ResourceAddress {
	return resourcev2.ResourceAddress{
		Provider: "test", Authority: "authority", Type: "opaque/type",
		Scope: []resourcev2.ScopeEntry{{Dimension: "team", Value: "blue"}}, ID: id,
	}
}

func pointWireRecord(id string) resourcev2.Record {
	return resourcev2.Record{
		Reference:      resourcev2.ResourceReference{Address: pointWireAddress(id)},
		Body:           resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{}},
		Representation: testRepresentation(),
		Coverage:       resourcev2.Coverage{Kind: "complete", Paths: []string{}},
	}
}

func pointWireObservations(ids ...string) []resourcev2.SourceObservation {
	observations := make([]resourcev2.SourceObservation, len(ids))
	for i, id := range ids {
		observations[i] = resourcev2.SourceObservation{Record: resourcev2.CompactSourceRecord(pointWireRecord(id))}
	}
	return observations
}

type pointWireCalls struct{ gets, enumerates atomic.Int32 }

// pointWireController serves the type: Get answers the record asked for,
// Enumerate lists the whole team, and Source list-watches it, as a Source that
// cannot watch one record does.
func pointWireController(t *testing.T, calls *pointWireCalls) *resourcev2.Controller[string] {
	t.Helper()
	controller, err := resourcev2.NewController(resourcev2.Config[string]{
		Catalog: func(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
			return resourcev2.Catalog{
				Provider: "test", Revision: "point-1", Coverage: resourcev2.Coverage{Kind: "complete", Paths: []string{}},
				Types: []resourcev2.ResourceType{pointWireType()},
			}, nil
		},
		Registrations: []resourcev2.Registration[string]{{
			Type: "opaque/type",
			Get: func(_ context.Context, _ *string, request resourcev2.GetRequest) (resourcev2.Record, error) {
				calls.gets.Add(1)
				return pointWireRecord(request.Reference.Address.ID), nil
			},
			Enumerate: func(context.Context, *string, resourcev2.EnumerateRequest) (resourcev2.SourcePage, error) {
				calls.enumerates.Add(1)
				records := []resourcev2.Record{pointWireRecord("widget-a"), pointWireRecord("widget-b")}
				return resourcev2.SourcePage{
					Records: records, Count: resourcev2.Count{Kind: "unknown"},
					Coverage: resourcev2.Coverage{Kind: "complete", Paths: []string{}}, Consistency: resourcev2.ConsistencyPointInTime,
				}, nil
			},
			Source: func(ctx context.Context, _ *string, _ resourcev2.SourceRequest, emitter resourcev2.SourceEmitter) error {
				if err := emitter.Snapshot(ctx, pointWireObservations("widget-b", "widget-a", "widget-c")); err != nil {
					return err
				}
				coverage := resourcev2.SourceCoverage{
					Enumeration: resourcev2.EnumerationExhausted, Consistency: resourcev2.ConsistencyBestEffort,
					Limitations: []string{},
				}
				if err := emitter.EndSnapshot(ctx, coverage, resourcev2.ContinuityBestEffort); err != nil {
					return err
				}
				changed := pointWireObservations("widget-c", "widget-a")
				return emitter.Changes(ctx, []resourcev2.SourceChange{
					{Kind: resourcev2.SourceChangeUpsert, Observation: &changed[0]},
					{Kind: resourcev2.SourceChangeUpsert, Observation: &changed[1]},
				}, nil)
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = controller.Close() })
	return controller
}

// withoutAnnounced makes the server see every call as a host that does not
// announce trait would make it: a host built on an SDK from before the trait.
func withoutAnnounced(trait resourcev2.Feature) []grpc.ServerOption {
	strip := func(ctx context.Context) context.Context {
		md, _ := metadata.FromIncomingContext(ctx)
		md = md.Copy()
		values := md.Get(featureExtensionsMetadata)
		for i, value := range values {
			values[i] = strings.Join(slices.DeleteFunc(strings.Split(value, ","), func(name string) bool {
				return name == string(trait)
			}), ",")
		}
		md.Set(featureExtensionsMetadata, values...)
		return metadata.NewIncomingContext(ctx, md)
	}
	return []grpc.ServerOption{
		grpc.UnaryInterceptor(func(
			ctx context.Context, request any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler,
		) (any, error) {
			return handler(strip(ctx), request)
		}),
		grpc.StreamInterceptor(func(
			srv any, stream grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler,
		) error {
			return handler(srv, &contextStream{ServerStream: stream, ctx: strip(stream.Context())})
		}),
	}
}

type contextStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s *contextStream) Context() context.Context { return s.ctx }

// pointWireRead opens a source of the one record widget-a in the scope the host
// builds for it from the catalog it was sent, and returns the IDs of the records
// each frame carried, in order, until the snapshot ends (snapshot) or the source
// ends (follow).
func pointWireRead(t *testing.T, client *Client, mode string) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	request := transportSourceRequest()
	request.Mode = mode
	request.Limits.MaxBatchItems = 8
	catalog, err := client.Catalog(ctx, resourcev2.CatalogRequest{Route: request.Target.Route})
	if err != nil {
		t.Fatal(err)
	}
	request.Target.Scope, err = resourcev2.ScopeForPointRead(pointWireAddress("widget-a"), catalog.Types[0])
	if err != nil {
		t.Fatal(err)
	}
	stream, err := client.OpenSourceStream(resourcev2.WithCatalogRevision(ctx, catalog.Revision), request)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	var ids []string
	for {
		frame, recvErr := stream.Recv()
		if recvErr != nil {
			t.Fatal(recvErr)
		}
		switch {
		case frame.Snapshot != nil:
			for _, observation := range frame.Snapshot.Observations {
				ids = append(ids, observation.Record.Reference.Address.ID)
			}
		case frame.Changes != nil:
			for _, change := range frame.Changes.Changes {
				ids = append(ids, "change:"+change.Observation.Record.Reference.Address.ID)
			}
		case frame.SnapshotEnd != nil && mode == resourcev2.SourceModeSnapshot, frame.Reset != nil:
			return ids
		case frame.Failed != nil:
			t.Fatalf("source failed: %+v", frame.Failed)
		}
	}
}

// A host that announced point reads is told which dimension selects an ID, reads
// the one record with one Get, and receives nothing of any other record, even
// from a Source that list-watches the collection.
func TestAPointReadCarriesOnlyTheOneRecordOverTheWire(t *testing.T) {
	calls := &pointWireCalls{}
	server := grpc.NewServer()
	RegisterServer(server, pointWireController(t, calls))
	client := NewClient(pipe(t, server))
	route := transportSourceRequest().Target.Route
	catalog, err := client.Catalog(context.Background(), resourcev2.CatalogRequest{Route: route})
	if err != nil {
		t.Fatal(err)
	}
	if !catalog.Types[0].QueryDimensions[1].SelectsID {
		t.Fatal("a host that announced point reads was not told which dimension selects an ID")
	}
	if got := pointWireRead(t, client, resourcev2.SourceModeSnapshot); !slices.Equal(got, []string{"widget-a"}) {
		t.Fatalf("snapshot carried %v", got)
	}
	if calls.gets.Load() != 1 || calls.enumerates.Load() != 0 {
		t.Fatalf("get called %d times and enumerate %d times, want 1 and 0", calls.gets.Load(), calls.enumerates.Load())
	}
	got := pointWireRead(t, client, resourcev2.SourceModeSnapshotAndUpdates)
	if !slices.Equal(got, []string{"widget-a", "change:widget-a"}) {
		t.Fatalf("followed source carried %v", got)
	}
}

// A host that predates point reads is sent the catalog it can admit and keeps the
// collection read it had, whatever scope it opens.
func TestAHostThatPredatesPointReadsKeepsItsCollectionRead(t *testing.T) {
	calls := &pointWireCalls{}
	server := grpc.NewServer(withoutAnnounced(resourcev2.FeaturePointReads)...)
	RegisterServer(server, pointWireController(t, calls))
	client := NewClient(pipe(t, server))
	ctx := context.Background()
	catalog, err := client.Catalog(ctx, resourcev2.CatalogRequest{Route: transportSourceRequest().Target.Route})
	if err != nil {
		t.Fatal(err)
	}
	if catalog.Types[0].QueryDimensions[1].SelectsID {
		t.Fatal("a host that predates point reads was sent a field it refuses")
	}
	// The scope such a host builds leaves the name any; a page may still name one.
	request := transportSourceRequest()
	request.Limits.MaxBatchItems = 8
	one := []string{"widget-a"}
	blue := []string{"blue"}
	request.Target.Scope = resourcev2.QueryScope{
		{Dimension: "team", Match: resourcev2.ScopeOneOf, Values: &blue},
		{Dimension: "name", Match: resourcev2.ScopeOneOf, Values: &one},
	}
	stream, err := client.OpenSourceStream(resourcev2.WithCatalogRevision(ctx, catalog.Revision), request)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	for {
		frame, recvErr := stream.Recv()
		if recvErr != nil {
			t.Fatal(recvErr)
		}
		if frame.SnapshotEnd != nil {
			break
		}
	}
	if calls.gets.Load() != 0 || calls.enumerates.Load() != 1 {
		t.Fatalf("get called %d times and enumerate %d times, want 0 and 1", calls.gets.Load(), calls.enumerates.Load())
	}
}
