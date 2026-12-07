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
		Derived: &resourcev2.DerivedFacts{Facts: map[string]resourcev2.FactValue{"images": resourcev2.StringsFact(items), "labels": resourcev2.StringMapFact(labels)}},
	}
	server := grpc.NewServer(ServerOptions()...)
	RegisterServer(server, &transportSourceProvider{callback: func(ctx context.Context, e resourcev2.SourceEmitter) error {
		if err := e.Snapshot(ctx, []resourcev2.SourceObservation{observation}); err != nil {
			return err
		}
		coverage := resourcev2.SourceCoverage{Enumeration: resourcev2.EnumerationExhausted, Consistency: resourcev2.ConsistencyBestEffort}
		if err := e.EndSnapshot(ctx, coverage, resourcev2.ContinuityBestEffort); err != nil {
			return err
		}
		change := resourcev2.SourceChange{Kind: resourcev2.SourceChangeUpsert, Observation: &observation}
		if err := e.Changes(ctx, []resourcev2.SourceChange{change}, nil); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}})
	client := sourceTCP(t, server)
	r := transportSourceRequest()
	r.Mode = resourcev2.SourceModeSnapshotAndUpdates
	stream, err := client.OpenSourceStream(acceptedCatalogContext(context.Background(), t, client, r.Target.Route), r)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	var snapshot, changes []resourcev2.SourceObservation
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
	if len(snapshot) != 1 || snapshot[0].Derived != nil || len(changes) != 1 || changes[0].Derived != nil {
		t.Fatalf("got %d snapshot and %d changed observations, want one of each without derived facts", len(snapshot), len(changes))
	}
}
