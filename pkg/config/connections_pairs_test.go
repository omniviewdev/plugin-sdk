package config_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
)

const (
	nodes      = "k8s:/nodes"
	nodeClaims = "k8s:karpenter.sh/nodeclaims"
	nodePools  = "k8s:karpenter.sh/nodepools"
)

func loadConsumer(t *testing.T, connections string) (config.PluginMeta, error) {
	t.Helper()
	var meta config.PluginMeta
	err := meta.Load(strings.NewReader("id: consumer\nrequires:\n  connections:\n" + connections))
	if err == nil {
		err = meta.Validate()
	}
	return meta, err
}

func consumerOf(t *testing.T, connections string) config.PluginMeta {
	t.Helper()
	meta, err := loadConsumer(t, connections)
	require.NoError(t, err)
	return meta
}

func ownerOf(operations []string, types ...string) config.PluginMeta {
	return config.PluginMeta{ID: "owner", Exports: &config.ExportsSpec{Connections: &config.ConnectionExport{
		Operations: operations, ResourceTypes: types,
	}}}
}

func everyOperation() []string { return []string{"catalog", "get", "enumerate", "update"} }

const karpenter = `    - plugin: owner
      grants:
        - {operations: [catalog, get, update], resource_types: ["k8s:/nodes", "k8s:karpenter.sh/nodeclaims"]}
        - {operations: [catalog, get], resource_types: ["k8s:karpenter.sh/nodepools"]}
`

// A list or an item written as null is not a list without it: nothing of a requirement is read over a null.
func TestARequirementHoldsNoNull(t *testing.T) {
	const head = "    - plugin: owner\n"
	const lists = head + "      operations: [get]\n      resource_types: [a/b]\n"
	for name, connections := range map[string]string{
		"grants beside the short form": lists + "      grants: null\n",
		"grants beside, written empty": lists + "      grants:\n",
		"operations beside grants": head + "      operations: null\n" +
			"      grants: [{operations: [get], resource_types: [a/b]}]\n",
		"null grants alone":           head + "      grants: null\n",
		"a null grant":                head + "      grants: [null, {operations: [get], resource_types: [a/b]}]\n",
		"a null list in a grant":      head + "      grants: [{operations: [get], resource_types: null}]\n",
		"a null type in a grant":      head + "      grants: [{operations: [get], resource_types: [null, a/b]}]\n",
		"a null operation in a grant": head + "      grants: [{operations: [~, get], resource_types: [a/b]}]\n",
		"a null type":                 head + "      operations: [get]\n      resource_types: [null, a/b]\n",
		"a null operation":            head + "      operations: [get, null]\n      resource_types: [a/b]\n",
		"a null list":                 head + "      operations: [get]\n      resource_types:\n",
		"a null requirement":          "    - null\n" + lists,
	} {
		_, err := loadConsumer(t, connections)
		assert.Error(t, err, name)
	}
}

// An owner that exports no connection offers nothing, and is said so like one that exports other types.
func TestAnOwnerWithoutExportsOffersNothing(t *testing.T) {
	for name, exports := range map[string]*config.ExportsSpec{"no exports": nil, "empty exports": {}} {
		owner := config.PluginMeta{ID: "owner", Exports: exports}

		_, err := config.GrantConnections(consumerOf(t, optional(karpenter)), owner)

		var refused *config.NotExportedError
		require.ErrorAs(t, err, &refused, name)
		assert.Len(t, refused.Missing, 8, name)
	}
}

// JSON that is read into a value that held another manifest keeps none of the other's connections.
func TestJSONReadIntoAUsedManifestKeepsNothingOfItsConnections(t *testing.T) {
	long := consumerOf(t, `    - plugin: owner
      optional: true
      grants: [{operations: [get, update], resource_types: [a/b]}]
`)
	long.Exports = ownerOf([]string{"get"}, "a/b").Exports
	short := consumerOf(t, "    - plugin: owner\n      operations: [get]\n      resource_types: [a/b]\n")
	var used config.PluginMeta
	read := func(from config.PluginMeta) {
		t.Helper()
		data, err := json.Marshal(from)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(data, &used))
	}
	read(long)

	read(short)

	assert.Equal(t, short.Requires, used.Requires)
	assert.False(t, used.Requires.Connections[0].Asks("update", "a/b"))
	assert.Nil(t, used.Exports)
	read(config.PluginMeta{ID: "consumer"})
	assert.Nil(t, used.Requires)
}

// typesNamed are n exact types, all different, from the given first one.
func typesNamed(first, n int) []string {
	names := make([]string, n)
	for i := range names {
		names[i] = "a/t" + strconv.Itoa(first+i)
	}
	return names
}

// The count is of operations times types, over all the grants of one requirement.
func TestARequirementAsksAtMostAThousandPairs(t *testing.T) {
	asking := func(grants ...config.RequirementGrant) config.PluginMeta {
		return config.PluginMeta{ID: "consumer", Requires: &config.RequiresSpec{
			Connections: []config.ConnectionRequirement{{Plugin: "owner", Grants: grants}},
		}}
	}
	grant := func(first, types int, operations ...string) config.RequirementGrant {
		return config.RequirementGrant{Operations: operations, ResourceTypes: typesNamed(first, types)}
	}

	require.NoError(t, asking(grant(0, 1000, "get")).Validate())
	require.Error(t, asking(grant(0, 1001, "get")).Validate())
	require.NoError(t, asking(grant(0, 250, everyOperation()...)).Validate())
	require.Error(t, asking(grant(0, 251, everyOperation()...)).Validate(), "several operations")
	require.NoError(t, asking(grant(0, 600, "get"), grant(600, 400, "get")).Validate())
	require.Error(t, asking(grant(0, 600, "get"), grant(600, 401, "get")).Validate(), "over only together")
}

func TestAnExportHoldsAtMostAThousandTypes(t *testing.T) {
	require.NoError(t, ownerOf([]string{"get"}, typesNamed(0, 1000)...).Validate())
	require.Error(t, ownerOf([]string{"get"}, typesNamed(0, 1001)...).Validate())
}

// optional is the requirement as one that the plugin runs without.
func optional(connections string) string { return connections + "      optional: true\n" }

func TestAnOperationOfOneGrantNeverReachesATypeOfAnother(t *testing.T) {
	consumer := consumerOf(t, karpenter)

	grant, err := config.GrantConnections(consumer, ownerOf(everyOperation(), nodes, nodeClaims, nodePools))

	require.NoError(t, err)
	assert.True(t, grant.Allows("update", nodes))
	assert.True(t, grant.Allows("update", nodeClaims))
	assert.True(t, grant.Allows("get", nodePools))
	assert.False(t, grant.Allows("update", nodePools), "NodePools were asked for get alone")
	assert.False(t, grant.Allows("enumerate", nodes))
	requirement := consumer.Requires.Connections[0]
	assert.True(t, requirement.Asks("get", nodePools))
	assert.False(t, requirement.Asks("update", nodePools))
}

func TestPairsHoldAlsoThroughAGroup(t *testing.T) {
	consumer := consumerOf(t, `    - plugin: owner
      grants:
        - {operations: [get], resource_types: ["k8s:karpenter.sh/*"]}
        - {operations: [update], resource_types: ["k8s:/nodes"]}
`)

	grant, err := config.GrantConnections(consumer, ownerOf(everyOperation(), "k8s:karpenter.sh/*", nodes))

	require.NoError(t, err)
	assert.True(t, grant.Allows("get", nodePools))
	assert.False(t, grant.Allows("update", nodePools))
	assert.False(t, grant.Allows("get", nodes))
	assert.True(t, grant.Allows("update", nodes))
}

func TestOneTypeInTwoGrantsHasTheOperationsOfBoth(t *testing.T) {
	consumer := consumerOf(t, `    - plugin: owner
      grants:
        - {operations: [get], resource_types: [a/b]}
        - {operations: [update, get], resource_types: [a/b, a/c]}
`)

	grant, err := config.GrantConnections(consumer, ownerOf(everyOperation(), "a/*"))

	require.NoError(t, err)
	assert.True(t, grant.Allows("get", "a/b"))
	assert.True(t, grant.Allows("update", "a/b"))
	assert.Equal(t, []config.ConnectionPair{
		{Operation: "get", ResourceType: "a/b"}, {Operation: "update", ResourceType: "a/b"},
		{Operation: "update", ResourceType: "a/c"}, {Operation: "get", ResourceType: "a/c"},
	}, consumer.Requires.Connections[0].Pairs())
}

func TestAHundredGrantsGiveTheirOwnPairsAndNoOther(t *testing.T) {
	var grants strings.Builder
	grants.WriteString("    - plugin: owner\n      grants:\n")
	for i := range 100 {
		operation := []string{"get", "update"}[i%2]
		fmt.Fprintf(&grants, "        - {operations: [%s], resource_types: [a/t%d]}\n", operation, i)
	}
	consumer := consumerOf(t, grants.String())

	grant, err := config.GrantConnections(consumer, ownerOf(everyOperation(), "a/*"))

	require.NoError(t, err)
	require.Len(t, consumer.Requires.Connections[0].Pairs(), 100)
	for i := range 100 {
		typ := "a/t" + strconv.Itoa(i)
		assert.Equal(t, i%2 == 0, grant.Allows("get", typ), typ)
		assert.Equal(t, i%2 == 1, grant.Allows("update", typ), typ)
	}
}

func TestTheShortFormIsOneGrant(t *testing.T) {
	// The requirement of Flux 0.4.2, which is released.
	flux := consumerOf(t, `    - plugin: owner
      operations: [catalog, get, enumerate, update]
      resource_types: ["k8s:kustomize.toolkit.fluxcd.io/*", "k8s:source.toolkit.fluxcd.io/*"]
`)
	long := consumerOf(t, `    - plugin: owner
      grants:
        - operations: [catalog, get, enumerate, update]
          resource_types: ["k8s:kustomize.toolkit.fluxcd.io/*", "k8s:source.toolkit.fluxcd.io/*"]
`)
	owner := ownerOf(everyOperation(), "k8s:kustomize.toolkit.fluxcd.io/*", "k8s:source.toolkit.fluxcd.io/*")

	given, err := config.GrantConnections(flux, owner)
	require.NoError(t, err)

	assert.Equal(t, long.Requires.Connections[0].Pairs(), flux.Requires.Connections[0].Pairs())
	assert.Empty(t, given.Missing())
	for _, operation := range everyOperation() {
		assert.True(t, given.Allows(operation, "k8s:source.toolkit.fluxcd.io/gitrepositories"), operation)
		assert.False(t, given.Allows(operation, nodes), operation)
	}
}

func TestARequirementHoldsOneFormAndNoEmptyList(t *testing.T) {
	for name, connections := range map[string]string{
		"both forms": `    - plugin: owner
      operations: [get]
      grants: [{operations: [get], resource_types: [a/b]}]
`,
		"grants beside an empty list": `    - plugin: owner
      resource_types: []
      grants: [{operations: [get], resource_types: [a/b]}]
`,
		"no form":            "    - plugin: owner\n",
		"no grant":           "    - plugin: owner\n      grants: []\n",
		"a grant of nothing": "    - plugin: owner\n      grants: [{}]\n",
		"no operation":       "    - plugin: owner\n      grants: [{operations: [], resource_types: [a/b]}]\n",
		"no type":            "    - plugin: owner\n      grants: [{operations: [get], resource_types: []}]\n",
		"a type twice":       "    - plugin: owner\n      grants: [{operations: [get], resource_types: [a/b, a/b]}]\n",
		"every type":         "    - plugin: owner\n      grants: [{operations: [get], resource_types: [\"*\"]}]\n",
		"an unknown key":     "    - plugin: owner\n      grants: [{operations: [get], types: [a/b]}]\n",
	} {
		_, err := loadConsumer(t, connections)
		assert.Error(t, err, name)
	}
}

func TestATypeThatIsNotExportedLosesThatTypeAlone(t *testing.T) {
	consumer := consumerOf(t, optional(karpenter))

	grant, err := config.GrantConnections(consumer, ownerOf(everyOperation(), nodes, nodeClaims))

	require.NoError(t, err)
	assert.True(t, grant.Allows("update", nodes))
	assert.True(t, grant.Allows("get", nodeClaims))
	assert.False(t, grant.Allows("get", nodePools))
	assert.Equal(t, []config.ConnectionPair{
		{Operation: "catalog", ResourceType: nodePools}, {Operation: "get", ResourceType: nodePools},
	}, grant.Missing())
}

func TestAnOperationThatIsNotExportedLosesThatOperationAlone(t *testing.T) {
	owner := ownerOf([]string{"catalog", "get"}, nodes, nodeClaims, nodePools)

	grant, err := config.GrantConnections(consumerOf(t, optional(karpenter)), owner)

	require.NoError(t, err)
	assert.True(t, grant.Allows("get", nodes))
	assert.False(t, grant.Allows("update", nodes))
	assert.Equal(t, []config.ConnectionPair{
		{Operation: "update", ResourceType: nodes}, {Operation: "update", ResourceType: nodeClaims},
	}, grant.Missing())
}

func TestARequiredRequirementIsGivenWholeOrRefused(t *testing.T) {
	_, err := config.GrantConnections(consumerOf(t, karpenter), ownerOf(everyOperation(), nodes, nodeClaims))

	var refused *config.NotExportedError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, []config.ConnectionPair{
		{Operation: "catalog", ResourceType: nodePools}, {Operation: "get", ResourceType: nodePools},
	}, refused.Missing)
	assert.NotContains(t, err.Error(), "karpenter")
}

func TestWhatIsGivenIsTheNarrowerOfWhatIsAskedAndExported(t *testing.T) {
	group := consumerOf(t, optional("    - plugin: owner\n      operations: [get]\n      resource_types: [a/*]\n"))
	grant, err := config.GrantConnections(group, ownerOf([]string{"get"}, "a/b", "c"))
	require.NoError(t, err)
	assert.True(t, grant.Allows("get", "a/b"))
	assert.False(t, grant.Allows("get", "a/c"), "not exported")
	assert.False(t, grant.Allows("get", "c"), "not asked")
	assert.Equal(t, []config.ConnectionPair{{Operation: "get", ResourceType: "a/*"}}, grant.Missing())

	one := consumerOf(t, "    - plugin: owner\n      operations: [get]\n      resource_types: [a/b]\n")
	grant, err = config.GrantConnections(one, ownerOf([]string{"get"}, "a/*"))
	require.NoError(t, err)
	assert.True(t, grant.Allows("get", "a/b"))
	assert.False(t, grant.Allows("get", "a/c"), "not asked")
	assert.Empty(t, grant.Missing())
}

func TestAnOwnerThatOffersNothingOfARequirementGrantsNothing(t *testing.T) {
	_, err := config.GrantConnections(consumerOf(t, optional(karpenter)), ownerOf(everyOperation(), "other/*"))

	var refused *config.NotExportedError
	require.ErrorAs(t, err, &refused)
	assert.Len(t, refused.Missing, 8)
}

func TestAGrantSurvivesTheJSONOfTheHostsState(t *testing.T) {
	consumer := consumerOf(t, karpenter)

	data, err := json.Marshal(consumer)
	require.NoError(t, err)
	var read config.PluginMeta
	require.NoError(t, json.Unmarshal(data, &read))

	require.NoError(t, read.Validate())
	assert.Equal(t, consumer.Requires, read.Requires)
}

// fuzzSelectors are the patterns a fuzzed manifest is made of: exact types, groups, and every type.
func fuzzSelectors() []string { return []string{"a/b", "a/c", "a/*", "a/b/*", "a/b/c", "a/", "d", "*"} }

// picked are the selectors whose bit is set, without one.
func picked(bits uint16, without string) []string {
	var out []string
	for i, one := range fuzzSelectors() {
		if bits&(1<<i) != 0 && one != without {
			out = append(out, one)
		}
	}
	return out
}

// exports is the rule of an export, written again: a pattern holds the type, and "*" only where a host counts it, and
// never for update.
func exports(patterns []string, operation, typ string, everyType bool) bool {
	return slices.ContainsFunc(patterns, func(pattern string) bool {
		if pattern == "*" {
			return everyType && operation != "update"
		}
		group, isGroup := strings.CutSuffix(pattern, "*")
		return pattern == typ || isGroup && len(typ) > len(group) && strings.HasPrefix(typ, group)
	})
}

// FuzzAGrantIsAskedAndExported holds every pair that is given to what was asked and to what was exported.
func FuzzAGrantIsAskedAndExported(f *testing.F) {
	f.Add(uint16(0b101), uint16(0b10), uint16(0b10000001), true)
	f.Add(uint16(0b100), uint16(0b1000), uint16(0b1100), false)
	f.Fuzz(func(t *testing.T, first, second, exported uint16, everyType bool) {
		operations := []string{"get", "update"}
		requirement := config.ConnectionRequirement{Plugin: "owner", Optional: true, Grants: []config.RequirementGrant{
			{Operations: []string{"get"}, ResourceTypes: picked(first, "*")},
			{Operations: []string{"update"}, ResourceTypes: picked(second, "*")},
		}}
		consumer := config.PluginMeta{ID: "consumer", Requires: &config.RequiresSpec{
			Connections: []config.ConnectionRequirement{requirement},
		}}
		owner := ownerOf(operations, picked(exported, "")...)
		var options []config.GrantOption
		if everyType {
			options = append(options, config.LendEveryType())
		}
		grant, err := config.GrantConnections(consumer, owner, options...)
		required := requirement
		required.Optional = false
		whole := config.PluginMeta{ID: "consumer", Requires: &config.RequiresSpec{
			Connections: []config.ConnectionRequirement{required},
		}}
		_, wholeErr := config.GrantConnections(whole, owner, options...)
		assert.Equal(t, err == nil && len(grant.Missing()) == 0, wholeErr == nil, "required is all or nothing")
		if err != nil {
			return
		}
		for _, operation := range operations {
			for _, typ := range []string{"a/b", "a/c", "a/b/c", "a/b/d", "a/x", "a/", "d", "e"} {
				given := exports(owner.Exports.Connections.ResourceTypes, operation, typ, everyType)
				assert.Equal(t, requirement.Asks(operation, typ) && given, grant.Allows(operation, typ),
					"%s %s: asked %v, exported %v", operation, typ, requirement.Grants, owner.Exports.Connections)
			}
		}
	})
}
