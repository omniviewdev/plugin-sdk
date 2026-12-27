package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A host that merely takes this SDK lends no more than before: "*" counts only for a host that says in code that it
// holds back what may not be lent.
func TestEveryTypeIsLentOnlyByAHostThatOptsIn(t *testing.T) {
	owner := exporting([]string{"get", "enumerate", "update"}, "*", "flux/*")
	require.NoError(t, owner.Validate(), "the owner loads either way")
	secrets := requiring([]string{"get"}, "flux/x", "k8s:/secrets")

	grant, err := GrantConnections(secrets, owner)
	require.NoError(t, err)
	assert.False(t, grant.Allows("get", "k8s:/secrets"))
	assert.Equal(t, []ConnectionPair{{Operation: "get", ResourceType: "k8s:/secrets"}}, grant.Missing())

	grant, err = GrantConnections(requiring([]string{"get", "update"}, "flux/x"), owner)
	require.NoError(t, err, "a named group is lent as before")
	assert.True(t, grant.Allows("update", "flux/x"))

	grant, err = GrantConnections(secrets, owner, LendEveryType())
	require.NoError(t, err)
	assert.True(t, grant.Allows("get", "k8s:/secrets"))
}

func TestAPatternIsNeverAllowedAsAType(t *testing.T) {
	const group = "k8s:karpenter.sh/*"
	grant, err := GrantConnections(requiring([]string{"get"}, group), exporting([]string{"get"}, group))
	require.NoError(t, err)
	for _, pattern := range []string{"k8s:karpenter.sh/*", "*", ""} {
		assert.False(t, grant.Allows("get", pattern), pattern)
	}
}

func TestAnExportThatLendsNothingIsRefused(t *testing.T) {
	require.Error(t, exporting([]string{"update"}, "*").Validate())
	require.NoError(t, exporting([]string{"update"}, "*", "a/*").Validate())
	require.NoError(t, exporting([]string{"get", "update"}, "*").Validate())
}

func TestAnInvalidManifestIsToldWithoutItsValues(t *testing.T) {
	valid := exporting([]string{"get"}, "a/*")
	for name, pair := range map[string][2]PluginMeta{
		"the consumer's": {requiring([]string{"get"}, "canary*"), valid},
		"the owner's":    {requiring([]string{"get"}, "a/b"), exporting([]string{"get"}, "canary*")},
	} {
		_, err := GrantConnections(pair[0], pair[1])
		require.Error(t, err, name)
		assert.NotContains(t, err.Error(), "canary", name)
	}
}
