package linktest_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/link"
	"github.com/omniviewdev/plugin-sdk/pkg/link/linktest"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// The cases of the links plan that every join must give the same links for, by the names the host knows them by.
var planCases = []string{ //nolint:gochecknoglobals // A fixed list that the test reads.
	"either end first: both orders give the same links",
	"as-of before, during and after",
	"removal of either key closes the link",
	"same_resource is symmetric and returned once",
	"same_resource writes no extra key rows",
	"combined spki and origin rule",
	"no self link",
	"out of reach gives a stub without value",
	"weak is marked weak",
	"weak is left out of checks by default",
	"conflict on one exclusive identity with two accounts",
	"fan-out truncates at 8 with a count, and the reverse side paginates",
	"sensitive values are hashed and withheld",
	"MaxNodeKeys is respected",
	"a recorded end joins a live end",
	"exclusive same_resource across two profiles of one account",
}

func TestTheCasesAreTheSixteenOfTheLinksPlanAndWellMade(t *testing.T) {
	names := make([]string, 0, len(planCases))
	for _, c := range linktest.Cases() {
		names = append(names, c.Name)
	}
	assert.Equal(t, planCases, names)
	for _, fault := range linktest.ValidateCases() {
		t.Error(fault)
	}
}

func TestTheStoreAndTheHubRunTheCasesTheyAreNamedFor(t *testing.T) {
	joins := map[string][]linktest.Join{}
	for _, c := range linktest.Cases() {
		joins[c.Name] = c.Joins
	}
	assert.Equal(t, []linktest.Join{linktest.JoinStore}, joins["as-of before, during and after"])
	assert.Equal(t, []linktest.Join{linktest.JoinStore}, joins["MaxNodeKeys is respected"])
	assert.Equal(t, []linktest.Join{linktest.JoinHub}, joins["out of reach gives a stub without value"])
	assert.Equal(t, []linktest.Join{linktest.JoinHub}, joins["weak is left out of checks by default"])
	assert.Equal(
		t,
		[]linktest.Join{linktest.JoinStore, linktest.JoinHub},
		joins["either end first: both orders give the same links"],
	)
}

func TestEveryCaseHoldsForTheReference(t *testing.T) {
	linktest.Run(t, linktest.JoinStore, linktest.Evaluate)
	linktest.Run(t, linktest.JoinHub, linktest.Evaluate)
}

// A case that its reference cannot fail checks nothing. Each member of an expectation is one a join can get wrong,
// and the comparison says so.
func TestAJoinThatSaysOtherLinksIsFound(t *testing.T) {
	var linked linktest.Case
	for _, c := range linktest.Cases() {
		if c.Name == "conflict on one exclusive identity with two accounts" {
			linked = c
		}
	}
	scenario := linked.Scenarios[0]
	want := scenario.Expect[0]
	got := linktest.Evaluate(t, linked, scenario, want)
	require.Empty(t, linktest.Differences(want, got))

	mutations := map[string]func(*linktest.Result){
		"no link":          func(r *linktest.Result) { r.Links = nil },
		"another end":      func(r *linktest.Result) { r.Links[0].To = "elsewhere" },
		"another strength": func(r *linktest.Result) { r.Links[0].Via.Strength = link.Weak },
		"another value":    func(r *linktest.Result) { r.Links[0].Via.Value = "i-0fedcba9876543210" },
		"another rule":     func(r *linktest.Result) { r.Links[0].Via.Rule = "another" },
		"another sense":    func(r *linktest.Result) { r.Links[0].Sense = linktest.SenseForward },
		"no conflict":      func(r *linktest.Result) { r.Links[0].Conflict = false },
		"a stub":           func(r *linktest.Result) { r.Links[0].Stub = true },
		"a second key": func(r *linktest.Result) {
			r.Links[0].Via.With = &link.Key{Kind: link.KindHTTPOrigin, Value: "https://x.example"}
		},
		"a link twice":      func(r *linktest.Result) { r.Links = append(r.Links, r.Links[0]) },
		"a cut":             func(r *linktest.Result) { r.Cuts = []linktest.Cut{{Rule: "x", Count: 1}} },
		"the ends reversed": nil,
	}
	for name, mutate := range mutations {
		if mutate == nil {
			continue
		}
		mutated := linktest.Result{
			Links:   slices.Clone(got.Links),
			Cuts:    slices.Clone(got.Cuts),
			Carried: slices.Clone(got.Carried),
		}
		mutate(&mutated)
		assert.NotEmpty(t, linktest.Differences(want, mutated), name)
	}

	reversed := linktest.Result{Links: slices.Clone(got.Links)}
	reversed.Links[0].From, reversed.Links[0].To = reversed.Links[0].To, reversed.Links[0].From
	assert.Empty(t, linktest.Differences(want, reversed), "a symmetric link is the same in either order")

	withCarried := want
	withCarried.Carried = []linktest.Carried{{Resource: "a", Keys: 2}}
	assert.Empty(
		t,
		linktest.Differences(
			withCarried,
			linktest.Result{
				Links:   got.Links,
				Carried: []linktest.Carried{{Resource: "a", Keys: 2}, {Resource: "b", Keys: 9}},
			},
		),
	)
	assert.NotEmpty(
		t,
		linktest.Differences(
			withCarried,
			linktest.Result{Links: got.Links, Carried: []linktest.Carried{{Resource: "a", Keys: 3}}},
		),
	)
}

func TestAWithheldValueIsTheSameWhateverItSays(t *testing.T) {
	var hidden linktest.Case
	for _, c := range linktest.Cases() {
		if c.Name == "sensitive values are hashed and withheld" {
			hidden = c
		}
	}
	scenario := hidden.Scenarios[0]
	want := scenario.Expect[0]
	got := linktest.Evaluate(t, hidden, scenario, want)
	require.Empty(t, linktest.Differences(want, got))
	assert.Empty(t, got.Links[0].Via.Value, "the reference says no value of a kind that is sensitive")
	assert.True(t, want.Links[0].Via.Withheld)
}

func ingressCatalog() resourcev2.Catalog {
	return resourcev2.Catalog{
		Provider: "acme", Revision: "rev-1", Coverage: resourcev2.Coverage{Kind: "complete", Paths: []string{}},
		Types: []resourcev2.ResourceType{{
			Type: "ingresses", IdentityDimensions: []resourcev2.Dimension{}, QueryDimensions: []resourcev2.Dimension{},
			Representations: []resourcev2.Representation{
				{ID: "document", Revision: "rep-1"},
			}, Capabilities: []resourcev2.Capability{},
			Keys: []link.KeyField{
				{
					Kind:         link.KindAWSVPCID,
					Path:         `metadata.annotations.example\.com/groups`,
					Split:        ",",
					Relationship: "uses",
				},
				{Kind: "acme.serial", Path: "spec.serial"},
			},
		}},
		KeyKinds: []link.KindSpec{
			{Name: "acme.serial", Form: link.FormLower, Cardinality: link.Exclusive, Strength: link.Strong},
		},
	}
}

func TestAPluginChecksItsCatalogAndSeesTheKeysItReads(t *testing.T) {
	catalog := ingressCatalog()
	assert.Empty(t, linktest.Check(catalog))
	linktest.Validate(t, catalog)

	body := []byte(`{"metadata": {"annotations": {"example.com/groups": "sg-0123456789abcdef0, nonsense"}},
	  "spec": {"serial": "SN-0001"}}`)
	assert.Equal(t, []link.Key{
		{Kind: link.KindAWSVPCID, Value: "sg-0123456789abcdef0", Relationship: "uses"},
		{Kind: "acme.serial", Value: "sn-0001"},
	}, linktest.Keys(t, catalog, "ingresses", body))

	catalog.Types[0].Keys[0].Relationship = "other.grants"
	assert.Len(t, linktest.Check(catalog), 1, "a relationship of another plugin's is not the plugin's to declare")
	catalog.Types[0].Keys[0].Relationship = "acme.grants"
	assert.Empty(t, linktest.Check(catalog))
	catalog.Types[0].Keys[1].Kind = "acme.unknown"
	assert.NotEmpty(t, linktest.Check(catalog))
}
