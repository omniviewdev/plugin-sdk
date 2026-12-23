package config

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func exporting(operations []string, types ...string) PluginMeta {
	export := &ConnectionExport{Operations: operations, ResourceTypes: types}
	return PluginMeta{ID: "owner", Exports: &ExportsSpec{Connections: export}}
}

func requiring(operations []string, types ...string) PluginMeta {
	return PluginMeta{ID: "consumer", Requires: &RequiresSpec{Connections: []ConnectionRequirement{
		{Plugin: "owner", Operations: operations, ResourceTypes: types},
	}}}
}

func TestAnOwnerExportsEveryTypeAndAConsumerAsksByName(t *testing.T) {
	owner := exporting([]string{"catalog", "get", "enumerate"}, "*")
	require.NoError(t, owner.Validate())

	grant, err := GrantConnections(requiring([]string{"get"}, "k8s:karpenter.sh/*", "k8s:/nodes"), owner, LendEveryType())

	require.NoError(t, err)
	assert.True(t, grant.Allows("get", "k8s:karpenter.sh/nodepools"))
	assert.True(t, grant.Allows("get", "k8s:/nodes"))
	assert.False(t, grant.Allows("get", "k8s:/pods"), "what was not asked for")
	assert.False(t, grant.Allows("get", "*"))
	require.Error(t, requiring([]string{"get"}, "*").Validate(), "a consumer names what it reads")
	require.Error(t, exporting([]string{"get"}, "k8s:*/*").Validate())
}

// "*" lends every type for reading. An update needs a type or a group that is named beside it.
func TestEveryTypeNeverCarriesUpdate(t *testing.T) {
	all := []string{"catalog", "get", "enumerate", "update"}

	_, err := GrantConnections(requiring([]string{"update"}, "k8s:/pods"), exporting(all, "*"), LendEveryType())
	require.Error(t, err)

	mixed := exporting(all, "*", "flux/source/*")
	grant, err := GrantConnections(requiring([]string{"get", "update"}, "flux/source/*"), mixed, LendEveryType())
	require.NoError(t, err)
	assert.True(t, grant.Allows("update", "flux/source/git"))
	_, err = GrantConnections(requiring([]string{"update"}, "k8s:/pods"), mixed, LendEveryType())
	require.Error(t, err)
	_, err = GrantConnections(requiring([]string{"update"}, "flux/*"), mixed, LendEveryType())
	require.Error(t, err, "wider than the named group")
}

// namedByExport reports whether a pattern of the export other than "*" holds the type.
func namedByExport(types []string, typ string) bool {
	return slices.ContainsFunc(types, func(x string) bool {
		return x != "*" && (x == typ || strings.HasSuffix(x, "/*") && strings.HasPrefix(typ, x[:len(x)-1]))
	})
}

func TestNoPairOfManifestsGivesAWriteThroughEveryType(t *testing.T) {
	exported := [][]string{{"*"}, {"*", "a/*"}, {"*", "a/b"}, {"a/*"}, {"*", "c"}}
	asked := [][]string{{"a/*"}, {"a/b"}, {"c"}, {"a/b", "c"}, {"d"}}
	operations := [][]string{{"get"}, {"update"}, {"get", "update"}}
	for _, types := range exported {
		owner := exporting([]string{"get", "update"}, types...)
		for _, wanted := range asked {
			for _, ops := range operations {
				grant, err := GrantConnections(requiring(ops, wanted...), owner, LendEveryType())
				if err != nil {
					continue
				}
				for _, typ := range []string{"a/b", "a/z", "c", "d", "e/f"} {
					if grant.Allows("update", typ) {
						assert.True(t, namedByExport(types, typ), "export %v, asked %v %v: update of %q", types, ops, wanted, typ)
					}
				}
			}
		}
	}
}

// What the named groups of a manifest granted before, they grant now.
func TestNamedGroupsGrantWhatTheyDid(t *testing.T) {
	groups := []string{
		"k8s:source.toolkit.fluxcd.io/*", "k8s:kustomize.toolkit.fluxcd.io/*", "k8s:helm.toolkit.fluxcd.io/*",
		"k8s:notification.toolkit.fluxcd.io/*", "k8s:image.toolkit.fluxcd.io/*",
	}
	all := []string{"catalog", "get", "enumerate", "update"}

	grant, err := GrantConnections(requiring(all, groups...), exporting(all, groups...))

	require.NoError(t, err)
	for _, operation := range all {
		assert.True(t, grant.Allows(operation, "k8s:helm.toolkit.fluxcd.io/helmreleases"), operation)
	}
	assert.False(t, grant.Allows("get", "k8s:helm.toolkit.fluxcd.io/"))
}

func TestARefusedGrantSaysWhereAndNotWhat(t *testing.T) {
	owner := exporting([]string{"get"}, "a/*")

	_, err := GrantConnections(requiring([]string{"get"}, "a/b", "canary/x"), owner)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "resource type 1")
	assert.Contains(t, err.Error(), "operation 0")
	assert.NotContains(t, err.Error(), "canary")

	_, err = GrantConnections(requiring([]string{"get", "update"}, "a/b"), owner)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "operation 1")

	narrow := exporting([]string{"get", "update"}, "*", "a/*")
	_, err = GrantConnections(requiring([]string{"get", "update"}, "a/b", "canary/x"), narrow, LendEveryType())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "resource type 1 of the requirement is not exported for update")
	assert.NotContains(t, err.Error(), "canary")
}

func TestAnExportOfNothingIsRefused(t *testing.T) {
	var none []string
	for _, types := range [][]string{nil, {}, none} {
		assert.Error(t, exporting([]string{"get"}, types...).Validate())
	}
}
