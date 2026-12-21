package resourcev2

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/link"
)

// goldenCatalog declares what a catalog of SDK v0.58.0 can: dimensions, scoped
// capabilities, facts, links, an environment, a history policy and keys. It
// declares no presentation, so the bytes it encodes to are the bytes the SDK
// before the member produced.
func goldenCatalog() Catalog {
	anyScope := QueryScope{{Dimension: "zone", Match: ScopeAny}, {Dimension: "name", Match: ScopeAny}}
	return Catalog{
		Provider: "fixture-plugin", Revision: "golden-1", Coverage: Coverage{Kind: "complete"},
		Types: []ResourceType{
			{
				Type: "widgets", DisplayName: "Widgets", Description: "Things that are made.",
				IdentityDimensions:    []Dimension{{Name: "zone"}},
				QueryDimensions:       []Dimension{{Name: "zone"}, {Name: "name", SelectsID: true}},
				Representations:       []Representation{{ID: "json", Revision: "1"}},
				DefaultRepresentation: "json",
				Capabilities: []Capability{
					{Operation: OperationEnumerate, Scope: anyScope},
					{Operation: OperationGet, Scope: anyScope},
					{Operation: OperationMutationUpdate, Scope: anyScope},
				},
				Facts: []FactField{{Name: "phase", Kind: FactKindString, Track: FactTrackChanges}},
				Links: []string{LinkRelationOwns},
				Environment: []EnvironmentIdentity{
					{Scheme: "fixture.zone.v1", ID: "zone-uid", Strength: EnvironmentStrong, Exclusive: true},
				},
				History: &HistoryPolicy{WithholdLabelValues: []string{"owner"}, RecordListings: true},
				Keys:    []link.KeyField{{Kind: link.KindIPAddress, Path: "status.address"}},
			},
			{
				Type: "gadgets", DisplayName: "Gadgets",
				Representations: []Representation{{ID: "json", Revision: "1"}},
				Capabilities:    []Capability{{Operation: OperationEnumerate, Scope: QueryScope{}}},
			},
		},
	}
}

// Pinned before the member existed. A change that moves either value changes the
// bytes of every catalog that declares no presentation, so a host that compares
// catalogs sees every plugin as changed.
const (
	goldenCatalogProtoDigest = "215ac6cc55f7b3ac4bb9eb52130605bc3d7a2cfe43f70084a0e4b82d1f1c3dce"
	goldenCatalogJSONDigest  = "7c7c2a1c9539b41806782c7d84d948be5cbfd3b42f8af526bb39a02c03e0a0a0"
)

func TestCatalogWithoutPresentationKeepsItsDigest(t *testing.T) {
	catalog := goldenCatalog()
	wire, err := ToProtoCatalog(catalog)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := proto.MarshalOptions{Deterministic: true}.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(encoded)
	if got := hex.EncodeToString(sum[:]); got != goldenCatalogProtoDigest {
		t.Errorf("proto digest = %s, want %s", got, goldenCatalogProtoDigest)
	}
	text, err := json.Marshal(catalog)
	if err != nil {
		t.Fatal(err)
	}
	sum = sha256.Sum256(text)
	if got := hex.EncodeToString(sum[:]); got != goldenCatalogJSONDigest {
		t.Errorf("json digest = %s, want %s", got, goldenCatalogJSONDigest)
	}
}
