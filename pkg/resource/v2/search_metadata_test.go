package resourcev2_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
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

const refuseShortName = "short name"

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

		{"1,024-rune description", description(sentence(160) + " " + repeated("é", 1024-161)), ""},
		{
			"1,025-rune description", description(sentence(160) + " " + repeated("é", 1025-161)),
			"description is longer than 1,024 characters",
		},
		{"160-rune first sentence", description(sentence(160) + " More."), ""},
		{"161-rune first sentence", description(sentence(161) + " More."), "first sentence of the description"},
		{"no description", description(""), ""},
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
