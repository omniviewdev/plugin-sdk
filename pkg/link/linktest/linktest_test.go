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

func TestCasesAreWellMade(t *testing.T) {
	for _, fault := range linktest.ValidateCases() {
		t.Error(fault)
	}
}

func TestMatchingCutCountsCannotValidateARootlessRead(t *testing.T) {
	cuts := []linktest.Cut{{Rule: "uses aws.vpc.id", Count: 1, Cause: linktest.CauseFanOut}}
	got := linktest.Result{Cuts: cuts}
	for _, want := range []linktest.Expectation{
		{At: 1, Cuts: cuts},
		{Window: &linktest.Window{From: 1, To: 2, Read: linktest.Changes}, Cuts: cuts},
		{Window: &linktest.Window{From: 1, To: 2, Read: linktest.Diff}, Cuts: cuts},
	} {
		assert.Contains(t, linktest.Differences(want, got), "Cuts require a Root")
		want.Root = "r"
		assert.Empty(t, linktest.Differences(want, got))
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
		"a second key": func(r *linktest.Result) {
			r.Links[0].Via.With = &link.Key{Kind: link.KindHTTPOrigin, Value: "https://x.example"}
		},
		"a link twice": func(r *linktest.Result) { r.Links = append(r.Links, r.Links[0]) },
		"a cut":        func(r *linktest.Result) { r.Cuts = []linktest.Cut{{Rule: "x", Count: 1}} },
	}
	for name, mutate := range mutations {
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

func TestWithheldEvidenceCannotLeakThroughAFlag(t *testing.T) {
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
	got.Links[0].Via.Value = "sn-0001"
	assert.NotEmpty(t, linktest.Differences(want, got))
}

// Every added sentence has a plausible wrong answer. Exercise the same comparison that Run uses.
func TestAJoinCannotPassWithTheWrongRead(t *testing.T) {
	cases := linktest.Cases()
	type result = linktest.Result
	for _, row := range []struct {
		name                 string
		number, world, query int
		mutate               func(*result)
	}{
		{"hidden holder consumes a slot", 17, 0, 0, func(r *result) { r.Links = r.Links[1:] }},
		{"hidden holder inflates cut", 17, 0, 1, func(r *result) { r.Cuts[0].Count++ }},
		{"host loses beyond link", 17, 1, 0, func(r *result) { r.BeyondLinks = nil }},
		{"conflict judged at link start", 18, 0, 2, func(r *result) { r.Links[0].Conflict = false }},
		{"first account fails to split interval", 18, 0, 3, func(r *result) { r.Changes = r.Changes[2:] }},
		{"diff clips the piece", 18, 0, 4, func(r *result) { r.Changes[0].From++ }},
		{"diff includes unchanged conflict", 18, 0, 5, func(r *result) {
			r.Changes = []linktest.LinkChange{{Kind: linktest.Added, At: 2}}
		}},
		{"old conflict persists", 18, 1, 1, func(r *result) { r.Links[0].Conflict = true }},
		{"wrong end of account piece", 18, 1, 2, func(r *result) { r.Changes[0].Until++ }},
		{"one link per origin", 19, 0, 0, func(r *result) { r.Links = append(r.Links, r.Links[0]) }},
		{"first origin instead of least", 19, 0, 0, func(r *result) {
			r.Links[0].Via.With.Value = "https://elsewhere.example"
		}},
		{"first spki instead of least", 19, 1, 0, func(r *result) { r.Links[0].Via.Value = "other" }},
		{"order by plugin", 20, 0, 0, func(r *result) { r.Links[0].To = "later-env" }},
		{"ninth holder", 21, 0, 0, func(r *result) { r.Links[0].From = "h9" }},
		{"holder cut cause", 21, 0, 0, func(r *result) { r.Cuts[0].Cause = "nodes" }},
		{"pairs omit the cut", 22, 0, 0, func(r *result) { r.Cuts = nil }},
		{"weak consumes last node", 23, 0, 0, func(r *result) { r.Links = nil }},
		{"dangling by kind", 23, 0, 0, func(r *result) { r.Dangling[0].Count++; r.Dangling = r.Dangling[:1] }},
		{"weak cut not reported when requested", 23, 0, 1, func(r *result) { r.Cuts = nil }},
		{"changes take maximum cut", 24, 0, 0, func(r *result) { r.Cuts[0].Count = 2 }},
		{"diff sums endpoint cuts", 24, 0, 1, func(r *result) { r.Cuts[0].Count = 4 }},
		{"hidden count via duplicates", 25, 0, 0, func(r *result) {
			r.BeyondLinks["r"] = append(r.BeyondLinks["r"], r.BeyondLinks["r"][0])
		}},
		{"beyond dedup across nodes", 25, 0, 0, func(r *result) { delete(r.BeyondLinks, "s") }},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := cases[row.number-1]
			s := c.Scenarios[row.world]
			want := s.Expect[row.query]
			got := linktest.Evaluate(t, c, s, want)
			require.Empty(t, linktest.Differences(want, got))
			row.mutate(&got)
			assert.NotEmpty(t, linktest.Differences(want, got))
		})
	}
}

func TestHiddenHoldersCannotChangeAnyPartOfTheVisibleRead(t *testing.T) {
	for _, n := range []int{17, 21, 22, 24} {
		c := linktest.Cases()[n-1]
		s := c.Scenarios[0]
		visible := s
		visible.Resources = slices.DeleteFunc(slices.Clone(s.Resources), func(r linktest.Resource) bool { return r.Outside })
		for _, e := range s.Expect {
			before := linktest.Evaluate(t, c, visible, e)
			after := linktest.Evaluate(t, c, s, e)
			assert.Equal(t, before, after, c.Name)
		}
	}
}

func TestDefaultReadSpendsNoNodeOrCutOnWeakLinks(t *testing.T) {
	c := linktest.Cases()[22]
	s := c.Scenarios[0]
	e := s.Expect[0]
	e.Mode = ""
	got := linktest.Evaluate(t, c, s, e)
	require.Empty(t, linktest.Differences(e, got))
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

// serviceCatalog declares the keys of a Service of Kubernetes under conditions: the groups of a load balancer are the
// Service's when its type is LoadBalancer, and the name of an ExternalName is its own.
func serviceCatalog() resourcev2.Catalog {
	catalog := ingressCatalog()
	catalog.KeyKinds = nil
	catalog.Types[0].Type = "services"
	catalog.Types[0].Keys = []link.KeyField{
		{
			Kind:         link.KindAWSVPCID,
			Path:         `metadata.annotations.example\.com/groups`,
			Split:        ",",
			Relationship: "uses",
			When:         &link.KeyCondition{Path: "spec.type", Values: []string{"LoadBalancer"}},
		},
		{
			Kind:         link.KindDNSName,
			Path:         "spec.externalName",
			Relationship: "exposes",
			When:         &link.KeyCondition{Path: "spec.type", Values: []string{"ExternalName"}},
		},
	}
	return catalog
}

// The keys that a body gives are what the join reads. A Service that is not a load balancer refers to nothing, a name
// that looks like a group in capitals joins no group, and the alias that Route 53 writes joins the load balancer that
// has the name: the links the reference makes over the keys that the declarations read, and no others.
func TestTheReferenceJoinsTheKeysThatTheDeclarationsReadAndNoOthers(t *testing.T) {
	typed := func(name string, keys ...link.KeyField) resourcev2.ResourceType {
		resource := ingressCatalog().Types[0]
		resource.Type, resource.Keys = name, keys
		return resource
	}
	balancer := &link.KeyCondition{Path: "spec.type", Values: []string{"LoadBalancer"}}
	catalog := ingressCatalog()
	catalog.KeyKinds = nil
	catalog.Types = []resourcev2.ResourceType{
		typed("services",
			link.KeyField{
				Kind: link.KindAWSVPCID, Path: `metadata.annotations.example\.com/groups`, Split: ",", Relationship: "uses",
				When: balancer,
			},
			link.KeyField{
				Kind: link.KindAWSELBDNS, Path: "status.loadBalancer.ingress.#.hostname", Relationship: "exposes",
				When: balancer,
			},
		),
		typed("securitygroups", link.KeyField{Kind: link.KindAWSVPCID, Path: "GroupId"}),
		typed("loadbalancers", link.KeyField{Kind: link.KindAWSELBDNS, Path: "DNSName"}),
		typed("recordsets", link.KeyField{Kind: link.KindAWSELBDNS, Path: "AliasTarget.DNSName", Relationship: "exposes"}),
	}
	linktest.Validate(t, catalog)

	const (
		groupA = "sg-0123456789abcdef0"
		groupB = "sg-0fedcba9876543210"
		dns    = "web-1234567890.us-west-2.elb.amazonaws.com"
	)
	service := func(kind string) string {
		return `{"metadata": {"annotations": {"example.com/groups": "` + groupA + `, SG-0FEDCBA9876543210, ` +
			`SG-0fedcba9876543210"}}, "spec": {"type": "` + kind + `"}, "status": {"loadBalancer": {"ingress": ` +
			`[{"hostname": "` + dns + `"}]}}}`
	}
	resource := func(id, plugin, typeName, body string) linktest.Resource {
		var keys []linktest.Key
		for _, key := range linktest.Keys(t, catalog, typeName, []byte(body)) {
			keys = append(keys, linktest.Key{Key: key})
		}
		return linktest.Resource{
			ID: id, Plugin: plugin, Environment: plugin + "-env", Type: typeName, Name: id, Keys: keys,
		}
	}
	scenario := linktest.Scenario{
		Name: "services, groups and a load balancer",
		Resources: []linktest.Resource{
			resource("balancer", "acme", "services", service("LoadBalancer")),
			resource("stale", "acme", "services", service("ClusterIP")),
			resource("group-a", "cloud", "securitygroups", `{"GroupId": "`+groupA+`"}`),
			resource("group-b", "cloud", "securitygroups", `{"GroupId": "`+groupB+`"}`),
			resource("load-balancer", "cloud", "loadbalancers", `{"DNSName": "`+dns+`"}`),
			resource("record", "cloud", "recordsets", `{"AliasTarget": {"DNSName": "dualstack.`+dns+`."}}`),
		},
	}
	rule := func(name, kind, relationship string) linktest.Rule {
		return linktest.Rule{
			Name: name, Join: linktest.RuleReference, Kind: kind, Relationship: relationship,
			Sense: linktest.SenseForward, Strength: link.Strong,
		}
	}
	uses := rule("uses aws.vpc.id", link.KindAWSVPCID, "uses")
	exposes := rule("exposes aws.elb.dns", link.KindAWSELBDNS, "exposes")
	made := func(r linktest.Rule, from, to, value string) linktest.Link {
		return linktest.Link{
			From: from, To: to, Relationship: r.Relationship, Sense: r.Sense,
			Via: linktest.Via{Kind: r.Kind, Value: value, Rule: r.Name, Strength: r.Strength},
		}
	}
	want := linktest.Expectation{
		At: 1, Mode: linktest.ModeAll,
		Links: []linktest.Link{
			made(uses, "balancer", "group-a", groupA),
			made(exposes, "balancer", "load-balancer", dns),
			made(exposes, "record", "load-balancer", dns),
		},
	}
	reading := linktest.Case{Name: "L3", Joins: []linktest.Join{linktest.JoinStore}, Rules: []linktest.Rule{uses, exposes}}
	got := linktest.Evaluate(t, reading, scenario, want)
	assert.Empty(t, linktest.Differences(want, got), "no link to group-b, and none from the Service of the past")
	assert.Empty(t, got.Dangling, "a value that no kind accepts is no reference that nothing holds")
}

func TestAPluginSeesNoKeyAndNoDropForARecordThatDoesNotMeetTheConditionOfAField(t *testing.T) {
	catalog := serviceCatalog()
	assert.Empty(t, linktest.Check(catalog))
	linktest.Validate(t, catalog)

	stale := `"metadata": {"annotations": {"example.com/groups": "sg-0123456789abcdef0, SG-0fedcba9876543210, web"}}`
	balancer := []byte(`{` + stale + `, "spec": {"type": "LoadBalancer"}}`)
	clusterIP := []byte(`{` + stale + `, "spec": {"type": "ClusterIP"}}`)
	assert.Equal(t,
		[]link.Key{{Kind: link.KindAWSVPCID, Value: "sg-0123456789abcdef0", Relationship: "uses"}},
		linktest.Keys(t, catalog, "services", balancer),
		"a group name, even in the form of an identifier in capitals, is no group")
	assert.Empty(t, linktest.Keys(t, catalog, "services", clusterIP), "a Service of the past refers to nothing")

	// Keys leaves out what a field reads and its kind refuses, so what is counted is read from the extractor that Keys
	// uses. A field that is not read counts nothing, as one whose path is absent does.
	table, err := link.Declarations{Owner: catalog.Provider, Kinds: catalog.KeyKinds}.Table()
	require.NoError(t, err)
	extractor, err := link.NewExtractor(table, catalog.Types[0].Keys)
	require.NoError(t, err)
	var drops []link.Drop
	count := func(d link.Drop) { drops = append(drops, d) }
	assert.Empty(t, extractor.Extract(clusterIP, nil, count))
	assert.Empty(t, drops)
	extractor.Extract(balancer, nil, count)
	assert.Len(t, drops, 2, "the same annotation on a Service that is read is counted: two values are no groups")

	catalog.Types[0].Keys[0].When.Path = "spec.items.#.type"
	assert.NotEmpty(t, linktest.Check(catalog), "a condition that reads every element is none that the host admits")
}
