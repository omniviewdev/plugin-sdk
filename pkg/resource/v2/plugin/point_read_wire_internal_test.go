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
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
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

// listWatchTeam is a Source that cannot watch one record: it emits the snapshot
// and a change of the whole team, widget-a among them.
func listWatchTeam(ctx context.Context, emitter resourcev2.SourceEmitter) error {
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
}

// pointWireController serves the type: Get answers the record asked for,
// Enumerate lists the whole team, and Source list-watches it, as a Source that
// cannot watch one record does. change, when set, alters the registration.
func pointWireController(
	t *testing.T, calls *pointWireCalls, change func(*resourcev2.Registration[string]),
) *resourcev2.Controller[string] {
	t.Helper()
	registration := resourcev2.Registration[string]{
		Type: "opaque/type",
		Get: func(_ context.Context, _ *string, request resourcev2.GetRequest) (resourcev2.Record, error) {
			calls.gets.Add(1)
			return pointWireRecord(request.Reference.Address.ID), nil
		},
		Enumerate: func(context.Context, *string, resourcev2.EnumerateRequest) (resourcev2.SourcePage, error) {
			calls.enumerates.Add(1)
			records := []resourcev2.Record{pointWireRecord("widget-a"), pointWireRecord("widget-b")}
			return resourcev2.SourcePage{
				Records: records, Count: resourcev2.Count{Kind: "unknown"}, Consistency: resourcev2.ConsistencyPointInTime,
				Coverage: resourcev2.Coverage{Kind: "complete", Paths: []string{}},
			}, nil
		},
		Source: func(ctx context.Context, _ *string, _ resourcev2.SourceRequest, emitter resourcev2.SourceEmitter) error {
			return listWatchTeam(ctx, emitter)
		},
	}
	if change != nil {
		change(&registration)
	}
	controller, err := resourcev2.NewController(resourcev2.Config[string]{
		Catalog: func(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
			return resourcev2.Catalog{
				Provider: "test", Revision: "point-1", Coverage: resourcev2.Coverage{Kind: "complete", Paths: []string{}},
				Types: []resourcev2.ResourceType{pointWireType()},
			}, nil
		},
		Registrations: []resourcev2.Registration[string]{registration},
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

// openPointWire opens a point read of the one record widget-a in the scope the
// host builds for it from the catalog it was sent.
func openPointWire(t *testing.T, client *Client, mode string) resourcev2.SourceStream {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	request := transportSourceRequest()
	request.Mode = mode
	request.Limits.MaxBatchItems = 8
	catalog, err := client.Catalog(ctx, resourcev2.CatalogRequest{Route: request.Target.Route})
	if err != nil {
		t.Fatal(err)
	}
	point := pointWireAddress("widget-a")
	request.Point = &point
	request.Target.Scope, err = resourcev2.ScopeForPointRead(point, catalog.Types[0])
	if err != nil {
		t.Fatal(err)
	}
	stream, err := client.OpenSourceStream(resourcev2.WithCatalogRevision(ctx, catalog.Revision), request)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stream.Close)
	return stream
}

// pointWireRead opens a point read of widget-a and returns the IDs of the records
// each frame carried, in order, until the snapshot ends (snapshot) or the source
// ends (follow).
func pointWireRead(t *testing.T, client *Client, mode string) []string {
	t.Helper()
	stream := openPointWire(t, client, mode)
	var ids []string
	for {
		frame, recvErr := stream.Recv()
		if recvErr != nil {
			t.Fatal(recvErr)
		}
		switch {
		case frame.Begin != nil && !frame.Begin.Point:
			t.Fatal("the plugin did not confirm the point read")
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
	RegisterServer(server, pointWireController(t, calls, nil))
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
	RegisterServer(server, pointWireController(t, calls, nil))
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

// directPointProvider implements SourceProvider itself, bypassing the
// controller's point dispatch: open is all it does for a source.
type directPointProvider struct {
	*resourcev2.Controller[string]
	open func(context.Context, resourcev2.SourceOpenRequest, resourcev2.SourceEmitter) error
}

func (p *directPointProvider) OpenSource(
	ctx context.Context, request resourcev2.SourceOpenRequest, emitter resourcev2.SourceEmitter,
) error {
	return p.open(ctx, request, emitter)
}

func listWatchOpen(ctx context.Context, _ resourcev2.SourceOpenRequest, emitter resourcev2.SourceEmitter) error {
	return listWatchTeam(ctx, emitter)
}

// A provider that rewrites the point of the request it was handed changes
// nothing the transport holds: its neighbour still never crosses the wire.
func TestAProviderCannotMoveThePointItWasHanded(t *testing.T) {
	provider := &directPointProvider{
		Controller: pointWireController(t, &pointWireCalls{}, nil),
		open: func(ctx context.Context, request resourcev2.SourceOpenRequest, emitter resourcev2.SourceEmitter) error {
			request.Point.ID = "widget-b"
			request.Point.Scope[0].Value = "red"
			if err := emitter.Snapshot(ctx, pointWireObservations("widget-b", "widget-a")); err != nil {
				return err
			}
			coverage := resourcev2.SourceCoverage{
				Enumeration: resourcev2.EnumerationExhausted, Consistency: resourcev2.ConsistencyPointInTime,
				Limitations: []string{},
			}
			return emitter.EndSnapshot(ctx, coverage, resourcev2.ContinuityNotApplicable)
		},
	}
	server := grpc.NewServer()
	RegisterServer(server, provider)
	got := pointWireRead(t, NewClient(pipe(t, server)), resourcev2.SourceModeSnapshot)
	if !slices.Equal(got, []string{"widget-a"}) {
		t.Fatalf("snapshot carried %v", got)
	}
}

// A provider's limitations can name another record, so a point read keeps the
// enumeration and consistency of a coverage and replaces any limitation with one
// fixed text, at the snapshot's end and on changes, even of a batch it dropped.
func TestAPointReadNeverForwardsTheProvidersLimitations(t *testing.T) {
	const secret = "widget-b"
	limited := func(text string) resourcev2.SourceCoverage {
		return resourcev2.SourceCoverage{
			Enumeration: resourcev2.EnumerationPartial, Consistency: resourcev2.ConsistencyBestEffort,
			Limitations: []string{"could not read " + text, text + " again"},
		}
	}
	provider := &directPointProvider{
		Controller: pointWireController(t, &pointWireCalls{}, nil),
		open: func(ctx context.Context, _ resourcev2.SourceOpenRequest, emitter resourcev2.SourceEmitter) error {
			if err := emitter.Snapshot(ctx, pointWireObservations("widget-a")); err != nil {
				return err
			}
			if err := emitter.EndSnapshot(ctx, limited(secret), resourcev2.ContinuityBestEffort); err != nil {
				return err
			}
			other := pointWireObservations("widget-c")
			coverage := limited(secret)
			return emitter.Changes(ctx, []resourcev2.SourceChange{
				{Kind: resourcev2.SourceChangeUpsert, Observation: &other[0]},
			}, &coverage)
		},
	}
	server := grpc.NewServer()
	RegisterServer(server, provider)
	stream := openPointWire(t, NewClient(pipe(t, server)), resourcev2.SourceModeSnapshotAndUpdates)
	var coverages []resourcev2.SourceCoverage
	for len(coverages) < 2 {
		frame, err := stream.Recv()
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case frame.SnapshotEnd != nil:
			coverages = append(coverages, frame.SnapshotEnd.Coverage)
		case frame.Changes != nil:
			if len(frame.Changes.Changes) != 0 || frame.Changes.Coverage == nil {
				t.Fatalf("changes = %+v", frame.Changes)
			}
			coverages = append(coverages, *frame.Changes.Coverage)
		}
	}
	for _, coverage := range coverages {
		kept := coverage.Enumeration == resourcev2.EnumerationPartial &&
			coverage.Consistency == resourcev2.ConsistencyBestEffort
		if !kept || len(coverage.Limitations) != 1 || strings.Contains(coverage.Limitations[0], secret) {
			t.Fatalf("coverage = %+v", coverage)
		}
	}
}

// pointWireWords reads a point read until it fails or resets and returns the
// words the host was given: the failure's error text or the reset's message.
func pointWireWords(t *testing.T, stream resourcev2.SourceStream) string {
	t.Helper()
	for {
		frame, err := stream.Recv()
		switch {
		case err != nil && resourcev2.ErrorCode(err) == "PERMISSION_DENIED":
			return err.Error()
		case err != nil:
			t.Fatalf("failure = %v", err)
		case frame.Reset != nil && frame.Reset.Reason == resourcev2.SourceResetSourceInvalidated:
			return frame.Reset.Message
		case frame.Reset != nil:
			t.Fatalf("reset = %+v", frame.Reset)
		}
	}
}

// A provider's own words can name another record, so a point read keeps the
// code and reason of a failure or reset and sends a fixed text with them.
func TestAPointReadNeverForwardsTheProvidersWords(t *testing.T) {
	const secret = "widget-b"
	for _, tc := range []struct {
		name string
		open func(context.Context, resourcev2.SourceOpenRequest, resourcev2.SourceEmitter) error
	}{
		{"a failure before the begin", func(context.Context, resourcev2.SourceOpenRequest, resourcev2.SourceEmitter) error {
			return resourcev2.NewError("PERMISSION_DENIED", "cannot read "+secret)
		}},
		{"a reset", func(ctx context.Context, _ resourcev2.SourceOpenRequest, emitter resourcev2.SourceEmitter) error {
			if err := emitter.Snapshot(ctx, pointWireObservations("widget-a")); err != nil {
				return err
			}
			return emitter.Reset(ctx, resourcev2.SourceResetSourceInvalidated, secret+" replaced it")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := &directPointProvider{Controller: pointWireController(t, &pointWireCalls{}, nil), open: tc.open}
			server := grpc.NewServer()
			RegisterServer(server, provider)
			stream := openPointWire(t, NewClient(pipe(t, server)), resourcev2.SourceModeSnapshot)
			if words := pointWireWords(t, stream); strings.Contains(words, secret) {
				t.Fatalf("the host was told %q", words)
			}
		})
	}
}

// The transport holds a point read for every provider: a provider that
// implements SourceProvider itself and emits its neighbours sends none of them.
func TestTheTransportCarriesOnlyThePointOfADirectProvider(t *testing.T) {
	provider := &directPointProvider{Controller: pointWireController(t, &pointWireCalls{}, nil), open: listWatchOpen}
	server := grpc.NewServer()
	RegisterServer(server, provider)
	client := NewClient(pipe(t, server))
	got := pointWireRead(t, client, resourcev2.SourceModeSnapshotAndUpdates)
	if !slices.Equal(got, []string{"widget-a", "change:widget-a"}) {
		t.Fatalf("followed source carried %v", got)
	}
}

// The plugin side refuses a point read of a type it cannot read by ID, whoever
// implements the source.
func TestTheTransportRefusesAPointReadWithoutReadByID(t *testing.T) {
	controller := pointWireController(t, &pointWireCalls{}, func(r *resourcev2.Registration[string]) { r.Get = nil })
	provider := &directPointProvider{Controller: controller, open: listWatchOpen}
	ctx := context.Background()
	request := transportSourceRequest()
	request.Limits.MaxBatchItems = 8
	point := pointWireAddress("widget-a")
	request.Point = &point
	scope, err := resourcev2.ScopeForPointRead(point, pointWireType())
	if err != nil {
		t.Fatal(err)
	}
	request.Target.Scope = scope
	_, err = sourceAdmission(acceptedCatalogContext(ctx, t, provider, request.Target.Route), provider, request)
	if resourcev2.ErrorCode(err) != "UNSUPPORTED" {
		t.Fatalf("admission = %v, want UNSUPPORTED", err)
	}
}

// A type that reads by ID and does not list serves a point read over the wire.
func TestAPointReadOfATypeThatOnlyReadsByID(t *testing.T) {
	calls := &pointWireCalls{}
	server := grpc.NewServer()
	RegisterServer(server, pointWireController(t, calls, func(r *resourcev2.Registration[string]) {
		r.Enumerate, r.Source = nil, nil
	}))
	client := NewClient(pipe(t, server))
	if got := pointWireRead(t, client, resourcev2.SourceModeSnapshot); !slices.Equal(got, []string{"widget-a"}) {
		t.Fatalf("snapshot carried %v", got)
	}
	if calls.gets.Load() != 1 {
		t.Fatalf("get called %d times, want 1", calls.gets.Load())
	}
}

// forgetPoint is a plugin that does not know the point of an open, as one built
// on an SDK before point reads ignores it.
type forgetPoint struct{ grpc.ServerStream }

func (s *forgetPoint) RecvMsg(m any) error {
	err := s.ServerStream.RecvMsg(m)
	if e, isEnvelope := m.(*envelope); isEnvelope {
		if open, isOpen := e.message.(*resourcepb.SourceOpenRequest); isOpen {
			open.Point = nil
		}
	}
	return err
}

// A plugin that serves a point open as a collection never gets a record to the
// host: the begin does not confirm the point, and the session fails, typed.
func TestAnUnconfirmedPointReadFailsBeforeAnyRecord(t *testing.T) {
	calls := &pointWireCalls{}
	server := grpc.NewServer(grpc.StreamInterceptor(func(
		srv any, stream grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler,
	) error {
		return handler(srv, &forgetPoint{ServerStream: stream})
	}))
	RegisterServer(server, pointWireController(t, calls, nil))
	client := NewClient(pipe(t, server))
	stream := openPointWire(t, client, resourcev2.SourceModeSnapshot)
	frame, err := stream.Recv()
	if resourcev2.ErrorCode(err) != "UNSUPPORTED" {
		t.Fatalf("first frame = %+v, %v; want UNSUPPORTED", frame, err)
	}
}

// A provider that scans other records before it finds the point opens the
// session at once: the begin reaches the host while it scans. Nothing else does,
// so no frame tells the host how many batches of others there were.
func TestAPointReadScanningOthersStillOpens(t *testing.T) {
	release := make(chan struct{})
	provider := &directPointProvider{
		Controller: pointWireController(t, &pointWireCalls{}, nil),
		open: func(ctx context.Context, _ resourcev2.SourceOpenRequest, emitter resourcev2.SourceEmitter) error {
			if err := emitter.Snapshot(ctx, pointWireObservations("widget-b", "widget-c")); err != nil {
				return err
			}
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
			if err := emitter.Snapshot(ctx, pointWireObservations("widget-a")); err != nil {
				return err
			}
			coverage := resourcev2.SourceCoverage{
				Enumeration: resourcev2.EnumerationExhausted, Consistency: resourcev2.ConsistencyPointInTime,
				Limitations: []string{},
			}
			return emitter.EndSnapshot(ctx, coverage, resourcev2.ContinuityNotApplicable)
		},
	}
	server := grpc.NewServer()
	RegisterServer(server, provider)
	client := NewClient(pipe(t, server))
	stream := openPointWire(t, client, resourcev2.SourceModeSnapshot)
	begin, err := stream.Recv()
	if err != nil || begin.Begin == nil || !begin.Begin.Point {
		t.Fatalf("begin = %+v, %v", begin, err)
	}
	close(release)
	found, err := stream.Recv()
	if err != nil || found.Snapshot == nil || len(found.Snapshot.Observations) != 1 ||
		found.Snapshot.Observations[0].Record.Reference.Address.ID != "widget-a" {
		t.Fatalf("snapshot = %+v, %v", found, err)
	}
	if end, endErr := stream.Recv(); endErr != nil || end.SnapshotEnd == nil {
		t.Fatalf("end = %+v, %v", end, endErr)
	}
}
