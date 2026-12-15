package plugin

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/grpc"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// derivedGetProvider is a direct Getter registered with RegisterServer, not an
// SDK Controller: its records carry derived facts the server must admit.
type derivedGetProvider struct {
	qualifiedProvider

	derived *resourcev2.DerivedFacts
}

func (p *derivedGetProvider) Get(ctx context.Context, in resourcev2.GetRequest) (resourcev2.Record, error) {
	record, err := p.qualifiedProvider.Get(ctx, in)
	record.Derived = p.derived
	return record, err
}

// A direct provider's derived facts that its catalog does not declare, or that
// fail their bounds, are dropped: the Get still returns the provider's record.
func TestServerAdmitsDirectProviderDerivedFacts(t *testing.T) {
	for name, derived := range map[string]*resourcev2.DerivedFacts{
		"undeclared": {Facts: map[string]resourcev2.FactValue{"image": resourcev2.StringFact("nginx")}},
		"invalid":    {Facts: map[string]resourcev2.FactValue{"Not A Fact": resourcev2.StringFact("nginx")}},
	} {
		t.Run(name, func(t *testing.T) {
			p := &derivedGetProvider{qualifiedProvider: qualifiedProvider{allowed: true}, derived: derived}
			s := grpc.NewServer(ServerOptions()...)
			RegisterServer(s, p)
			c := NewClient(pipe(t, s))
			record, err := c.Get(acceptedCatalogContext(context.Background(), t, c, testGet().Route), testGet())
			if err != nil {
				t.Fatalf("Get failed on derived facts: %v", err)
			}
			if record.Derived != nil || p.calls.Load() != 1 {
				t.Fatalf("derived %+v after %d calls, want dropped after one", record.Derived, p.calls.Load())
			}
		})
	}
}

// derivedPageProvider is a direct Enumerator serving one fixed page.
type derivedPageProvider struct {
	transportSourceProvider

	page resourcev2.SourcePage
}

func (p *derivedPageProvider) Enumerate(context.Context, resourcev2.EnumerateRequest) (resourcev2.SourcePage, error) {
	return p.page, nil
}

// A page whose records' derived facts each fit their own bound but together
// pass the response's node limit is served without them; a page within the
// limit keeps them.
func TestServerFitsPageDerivedFactsToWireLimits(t *testing.T) {
	record, err := (&qualifiedProvider{}).Get(context.Background(), testGet())
	if err != nil {
		t.Fatal(err)
	}
	ready := map[string]resourcev2.FactValue{"ready": resourcev2.BoolFact(true)}
	derived := &resourcev2.DerivedFacts{Links: make([]resourcev2.DerivedLink, resourcev2.MaxDerivedLinks)}
	for i := range derived.Links {
		target := record.Reference.Address
		target.ID = fmt.Sprint("member-", i)
		derived.Links[i] = resourcev2.DerivedLink{
			Relation: resourcev2.LinkRelationMemberOf, Direction: resourcev2.EdgeIncoming,
			Target: resourcev2.ResourceReference{Address: target}, Facts: ready,
		}
	}
	facts := []resourcev2.FactField{{Name: "ready", Kind: resourcev2.FactKindBool}}
	links := []string{resourcev2.LinkRelationMemberOf}
	if err = resourcev2.ValidateDerivedFacts(resourcev2.ResourceType{Facts: facts, Links: links}, *derived); err != nil {
		t.Fatalf("each record's derived facts must be admissible: %v", err)
	}
	probe := record
	probe.Derived = derived
	encoded, err := resourcev2.ToProtoRecord(probe)
	if err != nil {
		t.Fatal(err)
	}
	nodes, _ := protoWireCost(encoded.GetDerived().ProtoReflect())
	for _, tc := range []struct {
		records int
		kept    bool
	}{{2, true}, {MaxNodes/nodes + 1, false}} {
		page := resourcev2.SourcePage{Count: resourcev2.Count{Kind: "unknown"}, Coverage: resourcev2.Coverage{Kind: "complete", Paths: []string{}}, Consistency: resourcev2.ConsistencyPointInTime}
		for i := range tc.records {
			r := record
			r.Reference.Address.ID = fmt.Sprint("record-", i)
			r.Derived = derived
			page.Records = append(page.Records, r)
		}
		s := grpc.NewServer(ServerOptions()...)
		RegisterServer(s, &derivedPageProvider{transportSourceProvider: transportSourceProvider{facts: facts, links: links}, page: page})
		c := NewClient(pipe(t, s))
		target := transportSourceRequest().Target
		got, err := c.Enumerate(acceptedCatalogContext(context.Background(), t, c, target.Route), resourcev2.EnumerateRequest{Target: target})
		if err != nil || len(got.Records) != tc.records {
			t.Fatalf("%d records: page failed on derived facts: %v", tc.records, err)
		}
		for i := range got.Records {
			if (got.Records[i].Derived != nil) != tc.kept {
				t.Fatalf("%d records: record %d kept derived facts %v, want %v", tc.records, i, got.Records[i].Derived != nil, tc.kept)
			}
		}
	}
}

// snapshotThenChanges opens an updating source on server and returns the
// observations of its snapshot and of its first changes frame.
func snapshotThenChanges(t *testing.T, server *grpc.Server) (snapshot, changes []resourcev2.SourceObservation) {
	t.Helper()
	client := sourceTCP(t, server)
	r := transportSourceRequest()
	r.Mode = resourcev2.SourceModeSnapshotAndUpdates
	stream, err := client.OpenSourceStream(acceptedCatalogContext(context.Background(), t, client, r.Target.Route), r)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	for len(changes) == 0 {
		frame, err := stream.Recv()
		if err != nil {
			t.Fatal(err)
		}
		if frame.Failed != nil {
			t.Fatalf("source failed: %s", frame.Failed.Code)
		}
		if frame.Snapshot != nil {
			snapshot = append(snapshot, frame.Snapshot.Observations...)
		}
		if frame.Changes != nil {
			for _, change := range frame.Changes.Changes {
				changes = append(changes, *change.Observation)
			}
		}
	}
	return snapshot, changes
}

// emitSnapshotThenChange sends observations as the snapshot, then change as
// the first update, and holds the source open.
func emitSnapshotThenChange(observations []resourcev2.SourceObservation, change resourcev2.SourceObservation) func(context.Context, resourcev2.SourceEmitter) error {
	return func(ctx context.Context, e resourcev2.SourceEmitter) error {
		if err := e.Snapshot(ctx, observations); err != nil {
			return err
		}
		coverage := resourcev2.SourceCoverage{Enumeration: resourcev2.EnumerationExhausted, Consistency: resourcev2.ConsistencyBestEffort}
		if err := e.EndSnapshot(ctx, coverage, resourcev2.ContinuityBestEffort); err != nil {
			return err
		}
		if err := e.Changes(ctx, []resourcev2.SourceChange{{Kind: resourcev2.SourceChangeUpsert, Observation: &change}}, nil); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}
}

// A direct source provider's derived facts that the session type does not
// declare are dropped, as the SDK Controller drops its own; declared ones flow.
func TestSourceEmitterAdmitsDirectProviderDerivedFacts(t *testing.T) {
	record, err := (&qualifiedProvider{}).Get(context.Background(), testGet())
	if err != nil {
		t.Fatal(err)
	}
	other := record
	other.Reference.Address.ID = "opaque/other"
	declared := &resourcev2.DerivedFacts{Facts: map[string]resourcev2.FactValue{"image": resourcev2.StringFact("nginx")}}
	undeclared := &resourcev2.DerivedFacts{Facts: map[string]resourcev2.FactValue{"image": resourcev2.StringFact("nginx"), "other": resourcev2.BoolFact(true)}}
	server := grpc.NewServer(ServerOptions()...)
	RegisterServer(server, &transportSourceProvider{
		facts: []resourcev2.FactField{{Name: "image", Kind: resourcev2.FactKindString}},
		callback: emitSnapshotThenChange(
			[]resourcev2.SourceObservation{
				{Record: resourcev2.CompactSourceRecord(record), Derived: declared},
				{Record: resourcev2.CompactSourceRecord(other), Derived: undeclared},
			},
			resourcev2.SourceObservation{Record: resourcev2.CompactSourceRecord(record), Derived: undeclared},
		),
	})
	snapshot, changes := snapshotThenChanges(t, server)
	if len(snapshot) != 2 || snapshot[0].Derived == nil || snapshot[1].Derived != nil || len(changes) != 1 || changes[0].Derived != nil {
		t.Fatalf("snapshot %+v, changes %+v: want only the declared derived facts", snapshot, changes)
	}
}

// An observation or change that fits its frame only without its derived facts
// is sent without them: derived facts never fail a source.
func TestSourceEmitterDropsDerivedFactsOverFrame(t *testing.T) {
	record, err := (&qualifiedProvider{}).Get(context.Background(), testGet())
	if err != nil {
		t.Fatal(err)
	}
	record.Body = resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{"payload": {Kind: "string", String: strings.Repeat("x", 40<<10)}}}
	items := make([]string, resourcev2.MaxFactListItems)
	labels := make(map[string]string, resourcev2.MaxFactMapEntries)
	for i := range items {
		items[i] = strings.Repeat("i", resourcev2.MaxFactTextBytes)
		labels[fmt.Sprint("k", i)] = strings.Repeat("v", resourcev2.MaxFactTextBytes)
	}
	observation := resourcev2.SourceObservation{
		Record:  resourcev2.CompactSourceRecord(record),
		Derived: &resourcev2.DerivedFacts{Facts: map[string]resourcev2.FactValue{"images": resourcev2.StringsFact(items), "settings": resourcev2.StringMapFact(labels)}},
	}
	server := grpc.NewServer(ServerOptions()...)
	RegisterServer(server, &transportSourceProvider{
		facts:    []resourcev2.FactField{{Name: "images", Kind: resourcev2.FactKindStrings}, {Name: "settings", Kind: resourcev2.FactKindStringMap}},
		callback: emitSnapshotThenChange([]resourcev2.SourceObservation{observation}, observation),
	})
	snapshot, changes := snapshotThenChanges(t, server)
	if len(snapshot) != 1 || snapshot[0].Derived != nil || len(changes) != 1 || changes[0].Derived != nil {
		t.Fatalf("got %d snapshot and %d changed observations, want one of each without derived facts", len(snapshot), len(changes))
	}
}
