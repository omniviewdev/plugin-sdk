package plugin

import (
	"strconv"
	"testing"

	"google.golang.org/protobuf/proto"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// legacyWireCatalog is a catalog of n types that use only the members of SDK v0.58.0: one native query of six string
// properties each.
func legacyWireCatalog(n int) resourcev2.Catalog {
	properties := map[string]sdkaction.SchemaProperty{}
	for _, name := range []string{"a", "b", "c", "d", "e", "f"} {
		properties[name] = sdkaction.SchemaProperty{Type: "string"}
	}
	c := resourcev2.Catalog{
		Provider: "test", Revision: "catalog-1",
		Coverage: resourcev2.Coverage{Kind: "complete", Paths: []string{}},
		Types:    make([]resourcev2.ResourceType, n),
	}
	for i := range c.Types {
		c.Types[i] = resourcev2.ResourceType{
			Type:               "widgets" + strconv.Itoa(i),
			IdentityDimensions: []resourcev2.Dimension{},
			QueryDimensions:    []resourcev2.Dimension{},
			Representations:    []resourcev2.Representation{{ID: "document", Revision: "r1"}},
			Capabilities: []resourcev2.Capability{
				{Operation: resourcev2.OperationNativeQuery, Scope: resourcev2.QueryScope{}},
			},
			NativeQueries: []resourcev2.NativeQueryDescriptor{{
				Language: "query", InputSchema: sdkaction.Schema{Properties: properties},
			}},
		}
	}
	return c
}

// legacyBoundaryTypes is how many types of legacyWireCatalog the node walk of SDK v0.58.0 admitted: 10 nodes for the
// catalog and 105 for each type, against 4,194,304.
const legacyBoundaryTypes = (4194304 - 10) / 105

// The node walk of the domain is the budget a catalog meets first, and the wire admission of a catalog spells only what
// the catalog holds. A catalog right at the walk's budget with the members of v0.58.0 crosses the protobuf wire, in a
// response and as the catalog a plugin is sent over the host connections callback, and decodes back whole.
func TestACatalogAtTheV058BudgetBoundaryCrossesTheWire(t *testing.T) {
	p, err := resourcev2.ToProtoCatalog(legacyWireCatalog(legacyBoundaryTypes))
	if err != nil {
		t.Fatalf("the encoding of the catalog that v0.58.0 admitted: %v", err)
	}
	response := &resourcepb.Response{Version: contract.ResourceWire, Result: &resourcepb.Response_Catalog{Catalog: p}}
	encoded, err := proto.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	if err = ValidateWire(encoded, response.ProtoReflect().Descriptor()); err != nil {
		t.Fatalf("the wire refuses the catalog that v0.58.0 admitted: %v", err)
	}
	ProjectDelegatedCatalog(announcing(), response)
	back, err := resourcev2.FromProtoCatalog(response.GetCatalog())
	if err != nil || len(back.Types) != legacyBoundaryTypes {
		t.Fatalf("the catalog does not decode whole: %d types, %v", len(back.Types), err)
	}
	_, err = resourcev2.ToProtoCatalog(legacyWireCatalog(legacyBoundaryTypes + 1))
	if resourcev2.ErrorCode(err) != "RESOURCE_LIMIT" {
		t.Fatalf("one type over the budget: %v", err)
	}
}
