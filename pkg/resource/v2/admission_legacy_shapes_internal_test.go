package resourcev2

import (
	"strconv"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

// The catalogs below use only the members that SDK v0.58.0 had. admission_legacy_cost_internal_test.go pins what the
// node walk of v0.58.0 charged for them, and holds the walk of this SDK to the same numbers.

// legacyShape is a type of a catalog in one of the shapes that a plugin built before v0.59.0 serves.
type legacyShape struct {
	name string
	// perType is what the node walk of SDK v0.58.0 charged for one type of the shape, and the walk charged 10 for a
	// catalog of none (legacyCatalogNodes). Both were read off the walk of the v0.58.0 tag.
	perType int
	// wire and json are the first 8 bytes, in hex, of the SHA-256 of the protobuf (deterministic) and of the JSON
	// that SDK v0.58.0 wrote for the catalog of three types of the shape. A catalog that spells the same bytes
	// costs the wire and JSON readers what it cost then.
	wire, json string
	build      func(i int) ResourceType
}

// legacyCatalogNodes is what the node walk of SDK v0.58.0 charged for a catalog that holds no type.
const legacyCatalogNodes = 10

func legacyCapabilities(operations ...Operation) []Capability {
	capabilities := make([]Capability, len(operations))
	for i, operation := range operations {
		capabilities[i] = Capability{Operation: operation, Scope: QueryScope{}}
	}
	return capabilities
}

func legacyType(i int) ResourceType {
	return ResourceType{
		Type:               "widgets" + strconv.Itoa(i),
		IdentityDimensions: []Dimension{},
		QueryDimensions:    []Dimension{},
		Representations:    []Representation{{ID: "document", Revision: "r1"}},
		Capabilities:       []Capability{},
	}
}

// legacySchemaProperties is six string properties, as a native query declares for its input.
func legacySchemaProperties() map[string]sdkaction.SchemaProperty {
	properties := map[string]sdkaction.SchemaProperty{}
	for _, name := range []string{"a", "b", "c", "d", "e", "f"} {
		properties[name] = sdkaction.SchemaProperty{Type: "string"}
	}
	return properties
}

// legacyShapes are the shapes that the golden numbers cover. The first is the smallest a type can be, the second the
// shape of the review that found the regression (one native query capability and six string schema properties), the
// third a type that declares every verb with every legacy list present.
func legacyShapes() []legacyShape {
	return []legacyShape{
		{
			name: "the smallest type", perType: 21, wire: "a7daa415b51b1257", json: "4ed2d3edb6918953",
			build: legacyType,
		},
		{name: "a native query of six string properties", perType: 105,
			wire: "bed85651ae7e0089", json: "3bb7189f89832e1c", build: func(i int) ResourceType {
				t := legacyType(i)
				t.Capabilities = legacyCapabilities(OperationNativeQuery)
				t.NativeQueries = []NativeQueryDescriptor{{
					Language: "query", InputSchema: sdkaction.Schema{Properties: legacySchemaProperties()},
				}}
				return t
			}},
		{name: "every verb, with its dimensions", perType: 77,
			wire: "406f32f3f5817bb5", json: "597c38b4a1837370", build: func(i int) ResourceType {
				t := legacyType(i)
				t.IdentityDimensions = []Dimension{{Name: "team"}}
				t.QueryDimensions = []Dimension{{Name: "team"}}
				t.Description = "A description."
				t.Capabilities = legacyCapabilities(
					OperationGet, OperationEnumerate, OperationNativeQuery, OperationCreate, OperationMutationUpdate,
					OperationDelete,
				)
				for i := range t.Capabilities {
					t.Capabilities[i].Scope = QueryScope{{Dimension: "team", Match: ScopeAny}}
				}
				return t
			}},
	}
}

// legacyRequest is an update of the members that v0.58.0 had.
func legacyRequest() MutationRequest {
	return MutationRequest{
		Route: AccessRoute{Connection: "explicit"},
		Reference: ResourceReference{Address: ResourceAddress{
			Provider: "test", Authority: "authority", Type: "widgets", ID: "w1",
			Scope: []ScopeEntry{{Dimension: "team", Value: "blue"}},
		}},
		Operation: "update",
		Input:     Value{Kind: "map", Map: map[string]Value{"name": {Kind: "string", String: "w1"}}},
	}
}

func legacyCatalog(shape legacyShape, types int) Catalog {
	c := Catalog{
		Provider: "test", Revision: "catalog-1",
		Coverage: Coverage{Kind: "complete", Paths: []string{}},
		Types:    make([]ResourceType, types),
	}
	for i := range c.Types {
		c.Types[i] = shape.build(i)
	}
	return c
}
