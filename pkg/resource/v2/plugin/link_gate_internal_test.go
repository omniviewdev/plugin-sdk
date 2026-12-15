package plugin

import (
	"slices"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/link"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

const (
	// keysField is ResourceType.keys on the wire, after the history policy.
	keysField protowire.Number = 17
	// keyKindsField and connectionKeysField are Catalog.key_kinds and Catalog.connection_keys; 4 is retired.
	keyKindsField       protowire.Number = 6
	connectionKeysField protowire.Number = 7
	// recordListingsField is HistoryPolicy.record_listings; 1 and 2 are its sensitivity and withheld label patterns.
	recordListingsField protowire.Number = 3
)

// linkCatalog declares what the link gate withholds: a kind the plugin adds, the keys of the connection, the keys of
// two types and a history policy that opts a type in to being recorded from its lists.
func linkCatalog() resourcev2.Catalog {
	descriptor := func(name string) resourcev2.ResourceType {
		return resourcev2.ResourceType{
			Type: name, IdentityDimensions: []resourcev2.Dimension{}, QueryDimensions: []resourcev2.Dimension{},
			Representations: []resourcev2.Representation{testRepresentation()}, Capabilities: []resourcev2.Capability{},
			History: &resourcev2.HistoryPolicy{Sensitive: true, RecordListings: true},
			Keys: []link.KeyField{
				{Kind: link.KindAWSVPCID, Path: "status.groupId"},
				{Kind: "acme.serial", Path: "status.serial", Relationship: "uses"},
			},
		}
	}
	return resourcev2.Catalog{
		Provider: "acme", Revision: "link-1", Coverage: resourcev2.Coverage{Kind: "complete", Paths: []string{}},
		Types: []resourcev2.ResourceType{descriptor("cluster/gadget"), descriptor("cluster/widget")},
		KeyKinds: []link.KindSpec{
			{Name: "acme.serial", Form: link.FormLower, Cardinality: link.Exclusive, Strength: link.Strong},
		},
		ConnectionKeys: []link.ConnectionKey{{Kind: link.KindAWSAccount, Value: "123456789012"}},
	}
}

// wireFields lists the fields that a message carries on the wire.
func wireFields(t *testing.T, message proto.Message) []protowire.Number {
	t.Helper()
	encoded, err := proto.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	return fieldNumbers(t, encoded)
}

// checkLinkCatalog says what a host that announced keys, and one that announced history too, is sent of the catalog.
func checkLinkCatalog(t *testing.T, catalog *resourcepb.Catalog, keys, history bool) {
	t.Helper()
	fields := wireFields(t, catalog)
	for _, field := range []protowire.Number{keyKindsField, connectionKeysField} {
		if got := slices.Contains(fields, field); got != keys {
			t.Errorf("catalog field %d on the wire = %v, want %v", field, got, keys)
		}
	}
	if got := len(catalog.GetKeyKinds()) == 1 && len(catalog.GetConnectionKeys()) == 1; got != keys {
		t.Errorf("kinds and connection keys decoded = %v, want %v", got, keys)
	}
	for _, resourceType := range catalog.GetTypes() {
		checkLinkType(t, resourceType, keys, history)
	}
}

func checkLinkType(t *testing.T, resourceType *resourcepb.ResourceType, keys, history bool) {
	t.Helper()
	name := resourceType.GetType()
	if got := slices.Contains(wireFields(t, resourceType), keysField); got != keys {
		t.Errorf("type %s: keys on the wire = %v, want %v", name, got, keys)
	}
	if got := len(resourceType.GetKeys()) == 2; got != keys {
		t.Errorf("type %s: keys decoded = %v, want %v", name, got, keys)
	}
	policy := resourceType.GetHistory()
	if policy == nil {
		return
	}
	if got := slices.Contains(wireFields(t, policy), recordListingsField); got != (keys && history) {
		t.Errorf("type %s: record listings on the wire = %v", name, got)
	}
	if got := policy.GetRecordListings(); got != (keys && history) {
		t.Errorf("type %s: record listings decoded = %v, want %v", name, got, keys && history)
	}
	if !policy.GetSensitive() {
		t.Errorf("type %s: the history declarations the host reads were changed", name)
	}
}

// A host that predates link keys refuses a catalog with a field it does not know, even when it reads the history
// declarations that carry the opt-in, so a plugin states link declarations only to a host that announced it reads
// them, whatever else the host announced, and the SDK client announces it.
func TestLinkDeclarationsReachOnlyHostsThatAnnouncedThem(t *testing.T) {
	provider := &mixedAuthorityProvider{catalog: linkCatalog()}
	s := &server{impl: provider}
	for _, tc := range []struct {
		name      string
		announced []string
		keys      bool
		history   bool
	}{
		{"a host built before extension traits", nil, false, false},
		{"a host of SDK v0.45, which reads history", []string{v045Announces}, false, true},
		{"a host that announces every trait but link keys", []string{beforeLinkKeysAnnounces}, false, true},
		{"a host that announces only link keys", []string{"linkKeys"}, true, false},
		{"this SDK's client", []string{thisSDKAnnounces}, true, true},
		{"two headers", []string{"derivedFacts", "linkKeys"}, true, false},
		{"another case", []string{"LINKKEYS"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := s.Call(announcing(tc.announced...), environmentCatalogRequest())
			if err != nil {
				t.Fatal(err)
			}
			checkLinkCatalog(t, out.GetCatalog(), tc.keys, tc.history)
		})
	}
	own := provider.catalog
	if len(own.Types[0].Keys) != 2 || !own.Types[0].History.RecordListings || len(own.KeyKinds) != 1 ||
		len(own.ConnectionKeys) != 1 {
		t.Fatalf("the plugin's own catalog was rewritten: %#v", own)
	}
}

func TestAResponseWithNoCatalogIsLeftAlone(t *testing.T) {
	out := &resourcepb.Response{}
	withoutLinkKeys(out)
	if out.GetCatalog() != nil {
		t.Fatalf("the gate made a catalog: %v", out)
	}
}
