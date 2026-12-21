package resourcev2_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

func searchableType(name string) resourcev2.ResourceType {
	return resourcev2.ResourceType{
		Type: name, DisplayName: "Pods", Description: "Runs containers. Scheduled onto a node.",
		IdentityDimensions: []resourcev2.Dimension{}, QueryDimensions: []resourcev2.Dimension{},
		Representations: []resourcev2.Representation{{ID: "document", Revision: "rep-1"}},
		Capabilities:    []resourcev2.Capability{},
		ShortNames:      []string{"po", "pod2"},
		Categories:      []string{"all", "workloads"},
		Keywords:        []string{"container", "workload"},
	}
}

func searchableCatalog(types ...resourcev2.ResourceType) resourcev2.Catalog {
	return resourcev2.Catalog{
		Provider: "acme", Revision: "rev-1", Coverage: resourcev2.Coverage{Kind: "complete", Paths: []string{}},
		Types: types,
	}
}

func names(n int, width int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = strings.Repeat(string(rune('a'+i)), width)
	}
	return out
}

type typeEdit = func(*resourcev2.ResourceType)

func shortNames(w ...string) typeEdit { return func(r *resourcev2.ResourceType) { r.ShortNames = w } }
func categories(w ...string) typeEdit { return func(r *resourcev2.ResourceType) { r.Categories = w } }
func keywords(w ...string) typeEdit   { return func(r *resourcev2.ResourceType) { r.Keywords = w } }
func description(s string) typeEdit   { return func(r *resourcev2.ResourceType) { r.Description = s } }
func repeated(s string, n int) string { return strings.Repeat(s, n) }

const (
	refuseShortName       = "short name"
	refuseLongDescription = "description is longer than 1,024 characters"
)

func TestResourceTypeSearchMetadataLimits(t *testing.T) {
	sentence := func(n int) string { return strings.Repeat("a", n-1) + "." }
	for _, tc := range []struct {
		name   string
		mutate func(*resourcev2.ResourceType)
		want   string // A fragment of the refusal, or empty for a type that is admitted.
	}{
		{"no metadata", func(r *resourcev2.ResourceType) { r.ShortNames, r.Categories, r.Keywords = nil, nil, nil }, ""},
		{"empty lists", func(r *resourcev2.ResourceType) {
			r.ShortNames, r.Categories, r.Keywords = []string{}, []string{}, []string{}
		}, ""},
		{"short name po", shortNames("po"), ""},
		{"short name with digits", shortNames("k8s", "9"), ""},
		{"16-character short name", shortNames(repeated("a", 16)), ""},
		{"17-character short name", shortNames(repeated("a", 17)), refuseShortName},
		{"capitalised short name", shortNames("Po"), refuseShortName},
		{"short name with a hyphen", shortNames("my-crd"), refuseShortName},
		{"short name with a dot", shortNames("a.b"), refuseShortName},
		{"short name with a space", shortNames("p o"), refuseShortName},
		{"non-ASCII short name", shortNames("pé"), refuseShortName},
		{"short name that is not UTF-8", shortNames("\xff"), "UTF-8"},
		{"empty short name", shortNames(""), refuseShortName},
		{"duplicate short name", shortNames("po", "pd", "po"), "duplicate short name"},
		{"eight short names", shortNames(names(8, 2)...), ""},
		{"nine short names", shortNames(names(9, 2)...), "at most 8 short names"},

		{"eight categories", categories(names(8, 3)...), ""},
		{"nine categories", categories(names(9, 3)...), "categories: at most 8 keywords"},
		{"capitalised category", categories("All"), "categories: keyword must be lowercase"},
		{"category of two words", categories("all things"), "categories: keyword must be one word"},
		{"33-character category", categories(repeated("c", 33)), "categories: keyword must be 1 to 32"},
		{"duplicate category", categories("all", "all"), "categories: duplicate keyword"},

		{"eight keywords", keywords(names(8, 4)...), ""},
		{"nine keywords", keywords(names(9, 4)...), "keywords: at most 8 keywords"},
		{"capitalised keyword", keywords("Container"), "keywords: keyword must be lowercase"},
		{"keyword of two words", keywords("two words"), "keywords: keyword must be one word"},
		{"empty keyword", keywords(""), "keywords: keyword must be 1 to 32"},
		{"duplicate keyword", keywords("a", "a"), "keywords: duplicate keyword"},
		{"keyword with a right-to-left mark", keywords("ab\u200fc"), "keywords: keyword must be one word"},
		{"category with a bidi override", categories("ab\u202ec"), "categories: keyword must be one word"},
		{"no description", description(""), ""},
		{"no description limit on a host", description(sentence(310)), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			typ := searchableType("pods")
			tc.mutate(&typ)
			err := resourcev2.ValidateCatalog(searchableCatalog(typ))
			if tc.want == "" {
				require.NoError(t, err)
				_, encodeErr := resourcev2.ToProtoCatalog(searchableCatalog(typ))
				require.NoError(t, encodeErr)
				return
			}
			require.ErrorContains(t, err, tc.want)
			assert.Equal(t, "INVALID_REQUEST", resourcev2.ErrorCode(err))
			_, encodeErr := resourcev2.ToProtoCatalog(searchableCatalog(typ))
			require.Error(t, encodeErr, "the transport encoder runs the same rules")
		})
	}
}

// The description of a resource type existed before the search metadata. The limits on it are an author's rule: a host
// admits the catalog of a plugin built on SDK v0.58.0 as it always did, and only a plugin built on this SDK is held to
// them where it declares its catalog.
func TestResourceTypeDescriptionLimitsAreAuthoringRules(t *testing.T) {
	sentence := func(n int) string { return strings.Repeat("a", n-1) + "." }
	for _, tc := range []struct {
		name    string
		text    string
		refusal string // A fragment of the authoring error, or empty when both paths admit it.
	}{
		{"1,024-rune description", sentence(160) + " " + repeated("é", 1024-161), ""},
		{"1,025-rune description", sentence(160) + " " + repeated("é", 1025-161), refuseLongDescription},
		{"2,000-byte description", sentence(160) + " " + repeated("b", 2000-161), refuseLongDescription},
		{"160-rune first sentence", sentence(160) + " More.", ""},
		{"161-rune first sentence", sentence(161) + " More.", "first sentence of the description"},
		{"310-rune first sentence", sentence(310) + " More.", "first sentence of the description"},
		{"no description", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			typ := searchableType("pods")
			typ.Description = tc.text
			catalog := searchableCatalog(typ)
			features := resourcev2.FeatureSet{}

			require.NoError(t, resourcev2.ValidateCatalog(catalog))
			require.NoError(t, resourcev2.ValidateCatalogFeatures(catalog, features))
			encoded, err := resourcev2.ToProtoCatalog(catalog)
			require.NoError(t, err)
			decoded, err := resourcev2.FromProtoCatalog(encoded)
			require.NoError(t, err, "a host decodes what an older plugin sent")
			require.Equal(t, catalog, decoded)
			data, err := json.Marshal(catalog)
			require.NoError(t, err)
			var fromJSON resourcev2.Catalog
			require.NoError(t, json.Unmarshal(data, &fromJSON))
			require.Equal(t, catalog, fromJSON)

			if tc.refusal == "" {
				require.NoError(t, resourcev2.ValidateAuthoredCatalog(catalog))
				require.NoError(t, resourcev2.ValidateAuthoredCatalogFeatures(catalog, features))
				return
			}
			err = resourcev2.ValidateAuthoredCatalog(catalog)
			require.ErrorContains(t, err, tc.refusal)
			assert.Equal(t, "INVALID_REQUEST", resourcev2.ErrorCode(err))
			require.ErrorContains(t, resourcev2.ValidateAuthoredCatalogFeatures(catalog, features), tc.refusal)
		})
	}
}

// A catalog of a plugin built on SDK v0.58.0 keeps the bytes it had there, whatever its text: the proto encoding and
// the JSON are those of SDK v0.58.0 for the same declaration, so nothing a host hashes or compares has changed.
func TestLegacyCatalogKeepsItsBytes(t *testing.T) {
	sentence := strings.Repeat("a", 309) + "."
	long := sentence + " " + strings.Repeat("b", 2000-len(sentence)-1)
	catalog := searchableCatalog(resourcev2.ResourceType{
		Type: "pods", DisplayName: "Pods", Description: long,
		IdentityDimensions: []resourcev2.Dimension{}, QueryDimensions: []resourcev2.Dimension{},
		Representations: []resourcev2.Representation{{ID: "document", Revision: "rep-1"}},
		Capabilities:    []resourcev2.Capability{},
	})
	require.NoError(t, resourcev2.ValidateCatalog(catalog))
	encoded, err := resourcev2.ToProtoCatalog(catalog)
	require.NoError(t, err)
	wire, err := proto.MarshalOptions{Deterministic: true}.Marshal(encoded)
	require.NoError(t, err)
	assert.Equal(t, "037ed44a2a35041fa926c3a182ac572e52355a16bc2abe832633681dcf6d6bf3", sum(wire))
	data, err := json.Marshal(catalog)
	require.NoError(t, err)
	assert.Equal(t, "5cd31cb39b593cdf08a39012d107cfcc901d0e303ac4c8b56747921c512258e9", sum(data))
	require.Error(t, resourcev2.ValidateAuthoredCatalog(catalog), "an author is held to the new limits")
}

func sum(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

// A list of search words is bounded as the raw JSON is read, before the typed decode builds it: an over-long list and
// an over-long word are refused as a limit, not as a rule of the words.
func TestSearchWordListsAreBoundedInRawJSON(t *testing.T) {
	valid, err := json.Marshal(searchableCatalog(searchableType("pods")))
	require.NoError(t, err)
	members := map[string]string{
		"shortNames": `["po","pod2"]`, "categories": `["all","workloads"]`, "keywords": `["container","workload"]`,
	}
	quoted := func(n int, item string) string {
		return "[" + strings.TrimSuffix(strings.Repeat(strconv.Quote(item)+",", n), ",") + "]"
	}
	for _, tc := range []struct{ name, member, list string }{
		{"nine short names", "shortNames", quoted(9, "a")},
		{"ten thousand short names", "shortNames", quoted(10000, "a")},
		{"a long short name", "shortNames", quoted(1, strings.Repeat("a", 17))},
		{"nine categories", "categories", quoted(9, "a")},
		{"ten thousand categories", "categories", quoted(10000, "a")},
		{"a long category", "categories", quoted(1, strings.Repeat("a", 129))},
		{"nine keywords", "keywords", quoted(9, "a")},
		{"ten thousand keywords", "keywords", quoted(10000, "a")},
		{"a long keyword", "keywords", quoted(1, strings.Repeat("a", 129))},
		{"a number in keywords", "keywords", `[1]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := strings.Replace(string(valid), `"`+tc.member+`":`+members[tc.member], `"`+tc.member+`":`+tc.list, 1)
			require.NotEqual(t, string(valid), raw)
			var catalog resourcev2.Catalog
			decodeErr := json.Unmarshal([]byte(raw), &catalog)
			require.Error(t, decodeErr)
			if tc.name != "a number in keywords" {
				assert.Equal(t, "RESOURCE_LIMIT", resourcev2.ErrorCode(decodeErr))
			}
		})
	}
}

// A protobuf handed to the adapters directly is bounded the same way before any list is copied.
func TestSearchWordListsAreBoundedInProtobuf(t *testing.T) {
	encoded, err := resourcev2.ToProtoCatalog(searchableCatalog(searchableType("pods")))
	require.NoError(t, err)
	many := func(n int, item string) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = item
		}
		return out
	}
	for _, tc := range []struct {
		name string
		set  func(*resourcepb.ResourceType)
	}{
		{"nine short names", func(t *resourcepb.ResourceType) { t.ShortNames = many(9, "a") }},
		{"ten thousand short names", func(t *resourcepb.ResourceType) { t.ShortNames = many(10000, "a") }},
		{"a long short name", func(t *resourcepb.ResourceType) { t.ShortNames = many(1, strings.Repeat("a", 17)) }},
		{"nine categories", func(t *resourcepb.ResourceType) { t.Categories = many(9, "a") }},
		{"a long category", func(t *resourcepb.ResourceType) { t.Categories = many(1, strings.Repeat("a", 129)) }},
		{"nine keywords", func(t *resourcepb.ResourceType) { t.Keywords = many(9, "a") }},
		{"ten thousand keywords", func(t *resourcepb.ResourceType) { t.Keywords = many(10000, "a") }},
		{"a long keyword", func(t *resourcepb.ResourceType) { t.Keywords = many(1, strings.Repeat("a", 129)) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog := cloneCatalog(t, encoded)
			tc.set(catalog.GetTypes()[0])
			_, decodeErr := resourcev2.FromProtoCatalog(catalog)
			require.Error(t, decodeErr)
			assert.Equal(t, "RESOURCE_LIMIT", resourcev2.ErrorCode(decodeErr))
		})
	}
}

func TestResourceTypeSearchMetadataSurvivesTheWireAndJSON(t *testing.T) {
	want := searchableCatalog(searchableType("pods"), func() resourcev2.ResourceType {
		bare := searchableType("nodes")
		bare.ShortNames, bare.Categories, bare.Keywords = nil, nil, nil
		return bare
	}())
	require.NoError(t, resourcev2.ValidateCatalog(want))

	encoded, err := resourcev2.ToProtoCatalog(want)
	require.NoError(t, err)
	assert.Equal(t, []string{"po", "pod2"}, encoded.GetTypes()[0].GetShortNames())
	assert.Equal(t, []string{"all", "workloads"}, encoded.GetTypes()[0].GetCategories())
	assert.Equal(t, []string{"container", "workload"}, encoded.GetTypes()[0].GetKeywords())
	assert.Empty(t, encoded.GetTypes()[1].GetShortNames())
	decoded, err := resourcev2.FromProtoCatalog(encoded)
	require.NoError(t, err)
	assert.Equal(t, want, decoded)

	data, err := json.Marshal(want)
	require.NoError(t, err)
	var fromJSON resourcev2.Catalog
	require.NoError(t, json.Unmarshal(data, &fromJSON))
	assert.Equal(t, want, fromJSON)
	bare, err := json.Marshal(want.Types[1])
	require.NoError(t, err)
	for _, member := range []string{"shortNames", "categories", "keywords"} {
		assert.NotContains(t, string(bare), `"`+member+`"`, "a type that declares nothing emits no member")
	}

	for _, member := range []string{"shortNames", "categories", "keywords"} {
		var members map[string]json.RawMessage
		typed, marshalErr := json.Marshal(want.Types[0])
		require.NoError(t, marshalErr)
		require.NoError(t, json.Unmarshal(typed, &members))
		members[member] = json.RawMessage("null")
		nulled, marshalErr := json.Marshal(members)
		require.NoError(t, marshalErr)
		var typ resourcev2.ResourceType
		require.Error(t, json.Unmarshal(nulled, &typ), "%s may be absent and may not be null", member)
	}

	valid, err := json.Marshal(searchableType("pods"))
	require.NoError(t, err)
	raw := strings.Replace(string(valid), `"shortNames":["po","pod2"]`, `"shortNames":["my-crd"]`, 1)
	require.NotEqual(t, string(valid), raw)
	var typ resourcev2.ResourceType
	require.Error(t, json.Unmarshal([]byte(raw), &typ), "the strict decoder runs the same rules")

	over := cloneCatalog(t, encoded)
	over.Types[0].Keywords = []string{"Upper"}
	_, err = resourcev2.FromProtoCatalog(over)
	require.Error(t, err, "a host refuses a catalog that breaks the rules whatever its plugin sent")
}

func TestSearchMetadataIsAFeatureAHostMayAnnounce(t *testing.T) {
	assert.Equal(t, "searchMetadata", string(resourcev2.FeatureSearchMetadata))
	search, points := resourcev2.FeatureSearchMetadata, resourcev2.FeaturePointReads
	both := resourcev2.FeatureSet{Traits: []resourcev2.Feature{search, points}}
	require.NoError(t, resourcev2.ValidateFeatures(both))
	twice := resourcev2.FeatureSet{Traits: []resourcev2.Feature{search, search}}
	require.Error(t, resourcev2.ValidateFeatures(twice))
	require.Error(t, resourcev2.ValidateFeatures(resourcev2.FeatureSet{Traits: []resourcev2.Feature{"searchmetadata"}}))
}
