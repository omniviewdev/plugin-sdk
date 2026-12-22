package plugin

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"google.golang.org/grpc"
)

func emptyBindingEnumeration(context.Context, *string, resourcev2.EnumerateRequest) (resourcev2.SourcePage, error) {
	return resourcev2.SourcePage{
		Records:     []resourcev2.Record{},
		Count:       resourcev2.Count{Kind: "unknown"},
		Coverage:    resourcev2.Coverage{Kind: "complete", Paths: []string{}},
		Consistency: resourcev2.ConsistencyBestEffort,
	}, nil
}

func TestControllerSourceStopResetsBindingOverTransport(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	entered := make(chan struct{})
	catalogProvider := &transportSourceProvider{}
	controller, err := resourcev2.NewController(resourcev2.Config[string]{
		Catalog: catalogProvider.Catalog,
		Lifecycle: &resourcev2.Lifecycle[string]{
			LoadConnections: func(context.Context) ([]types.Connection, error) {
				return []types.Connection{{ID: "explicit"}}, nil
			},
			CreateClient: func(context.Context, types.Connection) (*string, error) {
				value := "client"
				return &value, nil
			},
			DestroyClient: func(context.Context, *string) error { return nil },
		},
		Registrations: []resourcev2.Registration[string]{{Type: "opaque/type", Enumerate: emptyBindingEnumeration, Source: func(ctx context.Context, _ *string, _ resourcev2.SourceRequest, emitter resourcev2.SourceEmitter) error {
			if err := emitter.EndSnapshot(ctx, resourcev2.SourceCoverage{Enumeration: resourcev2.EnumerationExhausted, Consistency: resourcev2.ConsistencyBestEffort}, resourcev2.ContinuityBestEffort); err != nil {
				return err
			}
			close(entered)
			<-ctx.Done()
			return ctx.Err()
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = controller.Close() })
	if _, err = controller.LoadConnections(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = controller.StartConnection(ctx, "explicit"); err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	RegisterServer(server, controller)
	client := NewClient(pipe(t, server))
	request := transportSourceRequest()
	request.Mode = resourcev2.SourceModeSnapshotAndUpdates
	stream, err := client.OpenSourceStream(acceptedCatalogContext(ctx, t, client, request.Target.Route), request)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	for range 2 {
		if _, err = stream.Recv(); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	stopped := make(chan error, 1)
	go func() { _, err := controller.StopConnection(ctx, "explicit"); stopped <- err }()
	frame, err := stream.Recv()
	if err != nil || frame.Reset == nil || frame.Reset.Reason != resourcev2.SourceResetBindingChanged {
		t.Fatalf("reset frame = %+v, err = %v", frame, err)
	}
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestControllerSourceEndWithTransientCatalogErrorResets(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var fail atomic.Bool
	catalogProvider := &transportSourceProvider{}
	controller, err := resourcev2.NewController(resourcev2.Config[string]{
		Catalog: func(ctx context.Context, request resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
			if fail.Load() {
				return resourcev2.Catalog{}, resourcev2.NewError("UNAVAILABLE", "catalog unavailable")
			}
			return catalogProvider.Catalog(ctx, request)
		},
		Lifecycle: &resourcev2.Lifecycle[string]{
			LoadConnections: func(context.Context) ([]types.Connection, error) {
				return []types.Connection{{ID: "explicit"}}, nil
			},
			CreateClient: func(context.Context, types.Connection) (*string, error) {
				value := "client"
				return &value, nil
			},
			DestroyClient: func(context.Context, *string) error { return nil },
		},
		Registrations: []resourcev2.Registration[string]{{Type: "opaque/type", Enumerate: emptyBindingEnumeration, Source: func(ctx context.Context, _ *string, _ resourcev2.SourceRequest, emitter resourcev2.SourceEmitter) error {
			if err := emitter.EndSnapshot(ctx, resourcev2.SourceCoverage{Enumeration: resourcev2.EnumerationExhausted, Consistency: resourcev2.ConsistencyBestEffort}, resourcev2.ContinuityBestEffort); err != nil {
				return err
			}
			fail.Store(true)
			return nil
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = controller.Close() })
	if _, err = controller.LoadConnections(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = controller.StartConnection(ctx, "explicit"); err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	RegisterServer(server, controller)
	client := NewClient(pipe(t, server))
	request := transportSourceRequest()
	request.Mode = resourcev2.SourceModeSnapshotAndUpdates
	stream, err := client.OpenSourceStream(acceptedCatalogContext(ctx, t, client, request.Target.Route), request)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	for range 2 {
		if _, err = stream.Recv(); err != nil {
			t.Fatal(err)
		}
	}
	frame, err := stream.Recv()
	if err != nil || frame.Reset == nil || frame.Reset.Reason != resourcev2.SourceResetSourceInvalidated {
		t.Fatalf("reset frame = %+v, err = %v", frame, err)
	}
}

// watchedCatalog serves the transport fixture's catalog: it counts the reads and
// can withdraw every capability of its type.
type watchedCatalog struct {
	transportSourceProvider
	reads     atomic.Int32
	withdrawn atomic.Bool
}

func (c *watchedCatalog) Catalog(
	ctx context.Context, request resourcev2.CatalogRequest,
) (resourcev2.Catalog, error) {
	c.reads.Add(1)
	catalog, err := c.transportSourceProvider.Catalog(ctx, request)
	if err == nil && c.withdrawn.Load() {
		catalog.Types = slices.Clone(catalog.Types)
		catalog.Types[0].Capabilities = nil
	}
	return catalog, err
}

// changeOnSignal is a source that ends an empty snapshot and then emits change
// each time it is asked for the next.
func changeOnSignal(
	next <-chan struct{}, change resourcev2.SourceChange,
) func(context.Context, *string, resourcev2.SourceRequest, resourcev2.SourceEmitter) error {
	return func(ctx context.Context, _ *string, _ resourcev2.SourceRequest, emitter resourcev2.SourceEmitter) error {
		coverage := resourcev2.SourceCoverage{
			Enumeration: resourcev2.EnumerationExhausted, Consistency: resourcev2.ConsistencyBestEffort,
		}
		err := emitter.EndSnapshot(ctx, coverage, resourcev2.ContinuityBestEffort)
		for err == nil {
			select {
			case <-next:
				err = emitter.Changes(ctx, []resourcev2.SourceChange{change}, nil)
			case <-ctx.Done():
				err = ctx.Err()
			}
		}
		return err
	}
}

func receiveFrame(t *testing.T, stream resourcev2.SourceStream) resourcev2.SourceFrame {
	t.Helper()
	frame, err := stream.Recv()
	if err != nil {
		t.Fatal(err)
	}
	return frame
}

// The catalog is read when a source opens and when its controller was told that
// it changed, however long the source runs and whichever side of the transport
// asks.
func TestControllerSourceReadsCatalogOnlyWhenToldItChanged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		record, err := (&qualifiedProvider{}).Get(t.Context(), testGet())
		if err != nil {
			t.Fatal(err)
		}
		catalog, next := &watchedCatalog{}, make(chan struct{})
		controller, err := resourcev2.NewController(resourcev2.Config[string]{
			Catalog: catalog.Catalog,
			Registrations: []resourcev2.Registration[string]{{
				Type: "opaque/type", Enumerate: emptyBindingEnumeration,
				Source: changeOnSignal(next, resourcev2.SourceChange{
					Kind:        resourcev2.SourceChangeUpsert,
					Observation: &resourcev2.SourceObservation{Record: resourcev2.CompactSourceRecord(record)},
				}),
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		server := grpc.NewServer()
		RegisterServer(server, controller)
		client := NewClient(pipe(t, server))
		request := transportSourceRequest()
		request.Mode = resourcev2.SourceModeSnapshotAndUpdates
		stream, err := client.OpenSourceStream(
			acceptedCatalogContext(t.Context(), t, client, request.Target.Route), request,
		)
		if err != nil {
			t.Fatal(err)
		}
		defer stream.Close()
		receiveFrame(t, stream) // begin
		receiveFrame(t, stream) // snapshot end
		opened := catalog.reads.Load()
		// Each change comes two seconds after the one before it.
		wantChanges := func(count int, reads int32) {
			t.Helper()
			for range count {
				time.Sleep(2 * time.Second)
				next <- struct{}{}
				if frame := receiveFrame(t, stream); frame.Changes == nil {
					t.Fatalf("frame = %+v, want changes", frame)
				}
			}
			if got := catalog.reads.Load() - opened; got != reads {
				t.Fatalf("the catalog was read %d times since the open, want %d", got, reads)
			}
		}
		wantChanges(3, 0)
		controller.CatalogChanged()
		wantChanges(2, 1)

		catalog.withdrawn.Store(true)
		controller.CatalogChanged()
		next <- struct{}{}
		frame := receiveFrame(t, stream)
		if frame.Reset == nil || frame.Reset.Reason != resourcev2.SourceResetBindingChanged {
			t.Fatalf("frame = %+v, want a reset before anything else is told", frame)
		}
	})
}
