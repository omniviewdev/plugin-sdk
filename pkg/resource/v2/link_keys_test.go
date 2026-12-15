package resourcev2_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/link"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

func cloneCatalog(t *testing.T, c *resourcepb.Catalog) *resourcepb.Catalog {
	t.Helper()
	clone, ok := proto.Clone(c).(*resourcepb.Catalog)
	require.True(t, ok)
	return clone
}

func linkedType(name string, keys ...link.KeyField) resourcev2.ResourceType {
	return resourcev2.ResourceType{
		Type: name, IdentityDimensions: []resourcev2.Dimension{}, QueryDimensions: []resourcev2.Dimension{},
		Representations: []resourcev2.Representation{{ID: "document", Revision: "rep-1"}},
		Capabilities:    []resourcev2.Capability{},
		History:         &resourcev2.HistoryPolicy{RecordListings: true}, Keys: keys,
	}
}

func linkedCatalog() resourcev2.Catalog {
	return resourcev2.Catalog{
		Provider: "acme", Revision: "rev-1", Coverage: resourcev2.Coverage{Kind: "complete", Paths: []string{}},
		Types: []resourcev2.ResourceType{
			linkedType("widgets",
				link.KeyField{
					Kind: link.KindAWSVPCID, Path: `metadata.annotations.example\.com/groups`, Split: ",", Relationship: "uses",
				},
				link.KeyField{Kind: "acme.serial", Path: "status.serial"},
			),
			linkedType("gadgets"),
		},
		KeyKinds: []link.KindSpec{
			{Name: "acme.serial", Form: link.FormHex, Prefix: "sn-", Cardinality: link.Exclusive, Strength: link.Strong},
		},
		ConnectionKeys: []link.ConnectionKey{{Kind: link.KindAWSAccount, Value: "123456789012"}},
	}
}

func TestLinkDeclarationsSurviveTheWireAndJSON(t *testing.T) {
	want := linkedCatalog()
	require.NoError(t, resourcev2.ValidateCatalog(want))

	encoded, err := resourcev2.ToProtoCatalog(want)
	require.NoError(t, err)
	decoded, err := resourcev2.FromProtoCatalog(encoded)
	require.NoError(t, err)
	assert.Equal(t, want, decoded)

	data, err := json.Marshal(want)
	require.NoError(t, err)
	var fromJSON resourcev2.Catalog
	require.NoError(t, json.Unmarshal(data, &fromJSON))
	assert.Equal(t, want, fromJSON)

	for _, member := range []string{"keyKinds", "connectionKeys"} {
		var members map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(data, &members))
		members[member] = json.RawMessage("null")
		nulled, marshalErr := json.Marshal(members)
		require.NoError(t, marshalErr)
		var c resourcev2.Catalog
		require.Error(t, json.Unmarshal(nulled, &c), "%s may be absent and may not be null", member)
	}
}

func TestACatalogWithoutLinkDeclarationsIsUnchanged(t *testing.T) {
	c := linkedCatalog()
	c.KeyKinds, c.ConnectionKeys = nil, nil
	c.Types = []resourcev2.ResourceType{linkedType("gadgets")}
	c.Types[0].History = nil
	data, err := json.Marshal(c)
	require.NoError(t, err)
	for _, member := range []string{"keys", "keyKinds", "connectionKeys", "recordListings"} {
		assert.NotContains(t, string(data), member, "a member that is not declared is not written")
	}
	encoded, err := resourcev2.ToProtoCatalog(c)
	require.NoError(t, err)
	assert.Empty(t, encoded.GetKeyKinds())
	assert.Empty(t, encoded.GetConnectionKeys())
	assert.Empty(t, encoded.GetTypes()[0].GetKeys())
}

func TestACatalogWithADeclarationThatIsWrongIsRefused(t *testing.T) {
	cases := map[string]func(*resourcev2.Catalog){
		"a kind nobody declared": func(c *resourcev2.Catalog) { c.Types[0].Keys[1].Kind = "acme.other" },
		"a kind under another plugin": func(c *resourcev2.Catalog) {
			c.KeyKinds[0].Name = "other.serial"
			c.Types[0].Keys[1].Kind = "other.serial"
		},
		"a path of a query":                  func(c *resourcev2.Catalog) { c.Types[0].Keys[0].Path = `spec.#(a=="b").c` },
		"a relationship of no vocabulary":    func(c *resourcev2.Catalog) { c.Types[0].Keys[0].Relationship = "Uses" },
		"a relationship with no plugin part": func(c *resourcev2.Catalog) { c.Types[0].Keys[0].Relationship = "acme" },
		"a connection key of the wrong form": func(c *resourcev2.Catalog) { c.ConnectionKeys[0].Value = "12345" },
		"more keys than a type declares": func(c *resourcev2.Catalog) {
			for i := range link.MaxKeyFieldsPerType {
				c.Types[0].Keys = append(c.Types[0].Keys, link.KeyField{Kind: link.KindAWSARN, Path: "a" + strings.Repeat("b", i)})
			}
		},
	}
	for name, mutate := range cases {
		c := linkedCatalog()
		mutate(&c)
		require.Error(t, resourcev2.ValidateCatalog(c), name)
		_, err := resourcev2.ToProtoCatalog(c)
		require.Error(t, err, "%s: a plugin never sends what it would be refused", name)
	}
	require.NoError(t, resourcev2.ValidateKeys(linkedCatalog()), "a provider checks its keys in its own tests")
}

func TestARelationshipOfThePluginsOwnIsAKeyRelationship(t *testing.T) {
	c := linkedCatalog()
	c.Types[0].Keys[0].Relationship = "acme.grants"
	require.NoError(t, resourcev2.ValidateKeys(c))
}

func TestADecoderRefusesWhatExceedsTheBounds(t *testing.T) {
	encoded, err := resourcev2.ToProtoCatalog(linkedCatalog())
	require.NoError(t, err)

	tooManyKeys := cloneCatalog(t, encoded)
	for range link.MaxKeyFieldsPerType {
		tooManyKeys.Types[0].Keys = append(tooManyKeys.Types[0].Keys, &resourcepb.KeyField{Kind: link.KindAWSARN, Path: "a"})
	}
	_, err = resourcev2.FromProtoCatalog(tooManyKeys)
	require.Error(t, err)

	tooManyKinds := cloneCatalog(t, encoded)
	for range link.MaxKindSpecs {
		tooManyKinds.KeyKinds = append(tooManyKinds.KeyKinds, &resourcepb.KeyKind{Name: "acme.x"})
	}
	_, err = resourcev2.FromProtoCatalog(tooManyKinds)
	require.Error(t, err)

	tooManyConnectionKeys := cloneCatalog(t, encoded)
	for range link.MaxConnectionKeys {
		tooManyConnectionKeys.ConnectionKeys = append(
			tooManyConnectionKeys.ConnectionKeys, &resourcepb.ConnectionKey{Kind: link.KindAWSAccount, Value: "123456789012"},
		)
	}
	_, err = resourcev2.FromProtoCatalog(tooManyConnectionKeys)
	require.Error(t, err)
}

func TestLinkKeysIsAFeatureAHostMayAnnounce(t *testing.T) {
	both := resourcev2.FeatureSet{
		Traits: []resourcev2.Feature{resourcev2.FeatureLinkKeys, resourcev2.FeatureHistoryDeclarations},
	}
	require.NoError(t, resourcev2.ValidateFeatures(both))
	assert.Equal(t, "linkKeys", string(resourcev2.FeatureLinkKeys))
	twice := resourcev2.FeatureSet{Traits: []resourcev2.Feature{resourcev2.FeatureLinkKeys, resourcev2.FeatureLinkKeys}}
	require.Error(t, resourcev2.ValidateFeatures(twice))
	require.Error(t, resourcev2.ValidateFeatures(resourcev2.FeatureSet{Traits: []resourcev2.Feature{"linkkeys"}}))
}

func TestTheRelationshipOfAPairRuleIsTheVocabulariesOwn(t *testing.T) {
	assert.Equal(t, link.RelationshipSameResource, string(resourcev2.RelSameResource))
	for _, rule := range link.PairRules() {
		assert.True(t, resourcev2.RelationshipType(rule.Relationship).Valid())
		assert.True(t, resourcev2.RelationshipType(rule.Relationship).Symmetric(), "a pair rule makes one thing seen twice")
	}
}
