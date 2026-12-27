package config_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
)

// An export may hold further grants: each its operations with its types, and an operation of one never reaches a type
// of another. operations and resource_types stay the first grant, which is all that an older host reads.

const lendingManifest = `id: owner
name: Owner
version: 1.0.0
capabilities: [resource]
exports:
  connections:
    operations: [get, update]
    resource_types: [k8s:/pools]
    grants:
      - operations: [get, enumerate]
        resource_types: [k8s:/overlays, k8s:/buffers]
`

func lender(t *testing.T) config.PluginMeta {
	t.Helper()
	var meta config.PluginMeta
	require.NoError(t, meta.Load(strings.NewReader(lendingManifest)))
	require.NoError(t, meta.Validate())
	return meta
}

func asking(optional bool, grants ...config.RequirementGrant) config.PluginMeta {
	return config.PluginMeta{ID: "borrower", Capabilities: []string{"resource"}, Requires: &config.RequiresSpec{
		Connections: []config.ConnectionRequirement{{Plugin: "owner", Optional: optional, Grants: grants}},
	}}
}

func grantOf(operations []string, types ...string) config.RequirementGrant {
	return config.RequirementGrant{Operations: operations, ResourceTypes: types}
}

func TestAnOperationOfOneExportGrantNeverReachesATypeOfAnother(t *testing.T) {
	grant, err := config.GrantConnections(asking(false,
		grantOf([]string{"get", "update"}, "k8s:/pools"), grantOf([]string{"get"}, "k8s:/overlays")), lender(t))

	require.NoError(t, err)
	assert.True(t, grant.Allows("update", "k8s:/pools"))
	assert.True(t, grant.Allows("get", "k8s:/overlays"))
	assert.False(t, grant.Allows("update", "k8s:/overlays"))
	assert.False(t, grant.Allows("enumerate", "k8s:/pools"))
}

func TestAPairThatNoGrantHoldsIsMissing(t *testing.T) {
	ask := grantOf([]string{"get", "update"}, "k8s:/buffers")

	_, err := config.GrantConnections(asking(false, ask), lender(t))
	var refused *config.NotExportedError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, []config.ConnectionPair{{Operation: "update", ResourceType: "k8s:/buffers"}}, refused.Missing)

	grant, err := config.GrantConnections(asking(true, ask), lender(t))
	require.NoError(t, err)
	assert.True(t, grant.Allows("get", "k8s:/buffers"))
	assert.False(t, grant.Allows("update", "k8s:/buffers"))
}

// Grants only give: what two of them hold of a type or a group is the sum.
func TestGrantsThatOverlapAddUp(t *testing.T) {
	owner := lender(t)
	owner.Exports.Connections.Grants = append(owner.Exports.Connections.Grants,
		grantOf([]string{"get", "update"}, "k8s:/overlays"), grantOf([]string{"get"}, "k8s:apps/deployments"))

	grant, err := config.GrantConnections(asking(true,
		grantOf([]string{"get", "update"}, "k8s:/overlays"), grantOf([]string{"get"}, "k8s:apps/*")), owner)

	require.NoError(t, err)
	assert.True(t, grant.Allows("get", "k8s:/overlays"))
	assert.True(t, grant.Allows("update", "k8s:/overlays"))
	assert.True(t, grant.Allows("get", "k8s:apps/deployments"))
	assert.False(t, grant.Allows("get", "k8s:apps/statefulsets"), "narrowed to what is lent")
}

func TestAnExportOfOneBlockMeansWhatItDid(t *testing.T) {
	export := config.ConnectionExport{Operations: []string{"get"}, ResourceTypes: []string{"a", "b"}}

	assert.Equal(t, []config.ConnectionPair{
		{Operation: "get", ResourceType: "a"}, {Operation: "get", ResourceType: "b"},
	}, export.Pairs())
}

func TestExportGrantsAreValidated(t *testing.T) {
	for name, export := range map[string]config.ConnectionExport{
		"nothing":           {},
		"no grants in list": {Operations: []string{"get"}, ResourceTypes: []string{"a"}, Grants: []config.RequirementGrant{}},
		"an empty grant":    {Grants: []config.RequirementGrant{{}}},
		"half a first block": {
			Operations: []string{"get"}, Grants: []config.RequirementGrant{grantOf([]string{"get"}, "a")},
		},
		"update of every type alone": {Grants: []config.RequirementGrant{grantOf([]string{"update"}, "*")}},
		"a grant that changes what it does not read": {Grants: []config.RequirementGrant{
			grantOf([]string{"get"}, "a"), grantOf([]string{"update"}, "b"),
		}},
		"a first block beside grants that reads nothing": {
			Operations: []string{"update"}, ResourceTypes: []string{"b"},
			Grants: []config.RequirementGrant{grantOf([]string{"get"}, "a")},
		},
		"too many types": {Grants: []config.RequirementGrant{
			grantOf([]string{"get"}, manyTypes(0, 1000)...), grantOf([]string{"get"}, "one/more"),
		}},
	} {
		meta := config.PluginMeta{ID: "owner", Exports: &config.ExportsSpec{Connections: &export}}
		require.Error(t, meta.Validate(), name)
	}
	only := config.ConnectionExport{Grants: []config.RequirementGrant{grantOf([]string{"get"}, "a")}}
	require.NoError(t, config.PluginMeta{ID: "owner", Exports: &config.ExportsSpec{Connections: &only}}.Validate())
}

func manyTypes(from, count int) []string {
	types := make([]string, count)
	for i := range types {
		types[i] = "g/t" + strconv.Itoa(from+i)
	}
	return types
}

func TestAnUpdateOfEveryTypeIsNoPairOfAnExport(t *testing.T) {
	export := config.ConnectionExport{Operations: []string{"get", "update"}, ResourceTypes: []string{"*", "a"}}

	assert.Equal(t, []config.ConnectionPair{
		{Operation: "get", ResourceType: "*"}, {Operation: "get", ResourceType: "a"},
		{Operation: "update", ResourceType: "a"},
	}, export.Pairs())
}

// Without grants a manifest means what it did: an export of update alone is taken.
func TestAnExportOfOneBlockMayStillLendUpdateAlone(t *testing.T) {
	export := config.ConnectionExport{Operations: []string{"update"}, ResourceTypes: []string{"a"}}

	require.NoError(t, config.PluginMeta{ID: "owner", Exports: &config.ExportsSpec{Connections: &export}}.Validate())
}
