package resourcev2

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/link"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

func signInTestEntries() []link.SignIn {
	return []link.SignIn{{
		Kind: link.KindAWSProfile, Value: "prod@0011223344556677",
		Parameters: map[string]string{link.ParameterCluster: "one"},
	}}
}

func signInTestConnection() types.Connection {
	connection := keysTestConnection()
	connection.SignIn = signInTestEntries()
	return connection
}

func TestTheSignInOfAConnectionIsCheckedWhereverItsMetadataIs(t *testing.T) {
	require.NoError(t, ValidateFeatures(FeatureSet{Traits: []Feature{FeatureConnectionSignIn}}))
	require.NoError(t, ValidateMetadata(signInTestConnection()))
	bad := signInTestConnection()
	bad.SignIn[0].Value = "c4n4ry"
	for where, check := range map[string]func() error{
		"a connection": func() error { return ValidateMetadata(bad) },
		"a list":       func() error { return ValidateMetadata([]types.Connection{bad}) },
		"a status":     func() error { return ValidateMetadata(types.ConnectionStatus{Connection: &bad}) },
	} {
		var refused *ResourceOperationError
		require.ErrorAs(t, check(), &refused, where)
		assert.Contains(t, refused.Message, "value", where)
		assert.NotContains(t, refused.Message, "c4n4ry", where)
	}
}

func TestACloneOfAConnectionOwnsItsSignIn(t *testing.T) {
	original := signInTestConnection()
	clone := CloneConnection(original)
	require.Equal(t, original.SignIn, clone.SignIn)
	clone.SignIn[0].Parameters[link.ParameterCluster] = "two"
	clone.SignIn[0].Value = "other@0011223344556677"
	assert.Equal(t, signInTestEntries(), original.SignIn)
}

// The sign-in is read from the plugin's configuration, as the keys are: it stays with a connection that is renamed and
// goes with one that is pointed elsewhere.
func TestAnOverrideKeepsTheSignInAsItKeepsTheKeys(t *testing.T) {
	ctx := t.Context()
	native := signInTestConnection()
	c := keysTestController(t, &native)
	_, err := c.LoadConnections(ctx)
	require.NoError(t, err)

	renamed := types.Connection{ID: "cluster", Name: "Renamed", Data: map[string]any{"context": "prod"}}
	updated, err := c.UpdateConnection(ctx, renamed)
	require.NoError(t, err)
	require.Equal(t, signInTestEntries(), updated.SignIn)

	elsewhere := types.Connection{ID: "cluster", Data: map[string]any{"context": "staging"}, SignIn: signInTestEntries()}
	_, err = c.UpdateConnection(ctx, elsewhere)
	require.NoError(t, err)
	got, err := c.GetConnection(ctx, "cluster")
	require.NoError(t, err)
	assert.Empty(t, got.SignIn, "what was read from another configuration, or a host sent, is not this one's")
}
