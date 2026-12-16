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
					When: &link.KeyCondition{Path: "spec.type", Values: []string{"LoadBalancer", "NodePort"}},
				},
				link.KeyField{
					Kind: "acme.serial", Path: "status.serial",
					When: &link.KeyCondition{Path: "spec.providerID", Values: []string{"acme://"}, Prefix: true},
				},
				link.KeyField{Kind: link.KindAWSARN, Path: "status.arn"},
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

func TestAConditionOnTheWireIsDecodedWithWhatItSaysAndIsCheckedAsADeclarationIs(t *testing.T) {
	encoded, err := resourcev2.ToProtoCatalog(linkedCatalog())
	require.NoError(t, err)
	keys := encoded.GetTypes()[0].GetKeys()
	require.Len(t, keys, 3)
	assert.Equal(t, "spec.type", keys[0].GetWhen().GetPath())
	assert.Equal(t, []string{"LoadBalancer", "NodePort"}, keys[0].GetWhen().GetValues())
	assert.False(t, keys[0].GetWhen().GetPrefix())
	assert.True(t, keys[1].GetWhen().GetPrefix())
	assert.Nil(t, keys[2].GetWhen(), "a field with no condition sends none")

	hostile := cloneCatalog(t, encoded)
	hostile.GetTypes()[0].GetKeys()[2].When = &resourcepb.KeyCondition{Path: "spec.items.#.type", Values: []string{"x"}}
	_, err = resourcev2.FromProtoCatalog(hostile)
	require.Error(t, err, "a condition that reads every element is refused by the receiver as it is by the sender")

	empty := cloneCatalog(t, encoded)
	empty.GetTypes()[0].GetKeys()[2].When = &resourcepb.KeyCondition{}
	_, err = resourcev2.FromProtoCatalog(empty)
	require.Error(t, err, "a condition with no path and no value is no condition")
}

func TestAConditionOnTheWireOwnsItsStorage(t *testing.T) {
	declared := linkedCatalog()
	encoded, err := resourcev2.ToProtoCatalog(declared)
	require.NoError(t, err)
	encoded.GetTypes()[0].GetKeys()[0].GetWhen().Values[0] = "changed"
	assert.Equal(t, "LoadBalancer", declared.Types[0].Keys[0].When.Values[0], "the message shares nothing with it")

	decoded, err := resourcev2.FromProtoCatalog(encoded)
	require.NoError(t, err)
	encoded.GetTypes()[0].GetKeys()[0].GetWhen().Values[0] = "again"
	assert.Equal(t, "changed", decoded.Types[0].Keys[0].When.Values[0], "it shares nothing with the message")
}

func TestACatalogWithoutLinkDeclarationsIsUnchanged(t *testing.T) {
	c := linkedCatalog()
	c.KeyKinds, c.ConnectionKeys = nil, nil
	c.Types = []resourcev2.ResourceType{linkedType("gadgets")}
	c.Types[0].History = nil
	data, err := json.Marshal(c)
	require.NoError(t, err)
	for _, member := range []string{"keys", "keyKinds", "connectionKeys", "recordListings", "when"} {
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
		"a path of a query": func(c *resourcev2.Catalog) { c.Types[0].Keys[0].Path = `spec.#(a=="b").c` },
		"a condition that reads every element": func(c *resourcev2.Catalog) {
			c.Types[0].Keys[0].When.Path = "spec.items.#.type"
		},
		"a condition of no value": func(c *resourcev2.Catalog) { c.Types[0].Keys[0].When.Values = nil },
		"a condition of too many values": func(c *resourcev2.Catalog) {
			c.Types[0].Keys[0].When.Values = make([]string, link.MaxConditionValues+1)
			for i := range c.Types[0].Keys[0].When.Values {
				c.Types[0].Keys[0].When.Values[i] = "v" + strings.Repeat("a", i)
			}
		},
		"a condition of a path of a query": func(c *resourcev2.Catalog) {
			c.Types[0].Keys[1].When.Path = `spec.#(a=="b").c`
		},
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

	tooManyValues := cloneCatalog(t, encoded)
	tooManyValues.Types[0].Keys[0].When.Values = make([]string, link.MaxConditionValues+1)
	_, err = resourcev2.FromProtoCatalog(tooManyValues)
	require.Error(t, err, "a condition lists at most 8 values, which the decoder checks before the declarations")
	assert.Equal(t, "RESOURCE_LIMIT", resourcev2.ErrorCode(err))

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
