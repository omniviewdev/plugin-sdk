package plugin

import (
	"context"
	"reflect"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

func derivedCatalog() resourcev2.Catalog {
	return resourcev2.Catalog{
		Provider: "derived", Revision: "derived-1", Coverage: resourcev2.Coverage{Kind: "complete", Paths: []string{}},
		Types: []resourcev2.ResourceType{{
			Type: "derived/type", IdentityDimensions: []resourcev2.Dimension{}, QueryDimensions: []resourcev2.Dimension{},
			Representations: []resourcev2.Representation{{ID: "document", Revision: "1"}}, Capabilities: []resourcev2.Capability{},
			Facts: []resourcev2.FactField{{Name: "kind", Kind: resourcev2.FactKindString}},
			Links: []string{resourcev2.LinkRelationOwns},
		}},
	}
}

// A host that predates derived facts refuses fields it does not know: a plugin
// sends them only to a host that announced it reads them, and the SDK client
// announces it.
func TestDerivedFactsReachOnlyAnnouncingHosts(t *testing.T) {
	provider := &mixedAuthorityProvider{catalog: derivedCatalog()}
	request := &resourcepb.Request{Version: contract.ResourceWire, Operation: &resourcepb.Request_CatalogRequest{
		CatalogRequest: &resourcepb.CatalogRequest{Route: &resourcepb.AccessRoute{Connection: "route"}},
	}}
	s := &server{impl: provider}
	old, err := s.Call(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if types := old.GetCatalog().GetTypes(); len(types) != 1 || types[0].Facts != nil || types[0].Links != nil {
		t.Fatalf("a host that did not announce derived facts received them: %v", types)
	}
	announced := metadata.NewIncomingContext(context.Background(), metadata.Pairs(featureExtensionsMetadata, "scopeValuesWatch,derivedFacts"))
	current, err := s.Call(announced, request)
	if err != nil {
		t.Fatal(err)
	}
	types := current.GetCatalog().GetTypes()
	if len(types) != 1 || len(types[0].GetFacts()) != 1 || !reflect.DeepEqual(types[0].GetLinks(), []string{"owns"}) {
		t.Fatalf("an announcing host lost derived facts: %v", types)
	}

	g := grpc.NewServer()
	RegisterServer(g, provider)
	catalog, err := NewClient(pipe(t, g)).Catalog(context.Background(), resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: "route"}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(catalog.Types[0].Facts, provider.catalog.Types[0].Facts) || !reflect.DeepEqual(catalog.Types[0].Links, provider.catalog.Types[0].Links) {
		t.Fatalf("the SDK client did not receive derived facts: %+v", catalog.Types[0])
	}
}

func TestWithoutDerivedFactsNeverRewritesTheProvider(t *testing.T) {
	derived := &resourcev2.DerivedFacts{Facts: map[string]resourcev2.FactValue{"kind": resourcev2.StringFact("Pod")}}
	plain := []resourcev2.SourceObservation{{}, {}}
	if got := observationsWithoutDerived(plain); &got[0] != &plain[0] {
		t.Fatal("observations without derived facts were copied")
	}
	observations := []resourcev2.SourceObservation{{}, {Derived: derived}}
	if got := observationsWithoutDerived(observations); got[1].Derived != nil || observations[1].Derived != derived {
		t.Fatalf("stripped %+v from provider observations %+v", got, observations)
	}
	upsert := resourcev2.SourceObservation{Derived: derived}
	changes := []resourcev2.SourceChange{{Kind: resourcev2.SourceChangeUpsert, Observation: &upsert}, {Kind: resourcev2.SourceChangeRemove}}
	if got := changesWithoutDerived(changes); got[0].Observation.Derived != nil || upsert.Derived != derived || changes[0].Observation != &upsert {
		t.Fatal("stripping changed the provider's changes")
	}
	response := &resourcepb.Response{Result: &resourcepb.Response_Page{Page: &resourcepb.SourcePage{Records: []*resourcepb.Record{{Derived: &resourcepb.DerivedFacts{}}}}}}
	withoutDerivedFacts(response)
	if response.GetPage().GetRecords()[0].Derived != nil {
		t.Fatal("a page record kept derived facts")
	}
}
