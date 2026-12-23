package resourcev2

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/ident"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

func formerConnection() types.Connection {
	connection := keysTestConnection()
	connection.FormerIDs = types.FormerIDs{"old-name", "older-name"}
	return connection
}

func TestFormerIDsAreBounded(t *testing.T) {
	require.NoError(t, ValidateFeatures(FeatureSet{Traits: []Feature{FeatureConnectionFormerIDs}}))
	require.NoError(t, ValidateMetadata(formerConnection()))
	for name, former := range map[string]types.FormerIDs{
		"five":     {"a", "b", "c", "d", "e"},
		"empty":    {""},
		"too long": {strings.Repeat("c", ident.MaxConnectionIDBytes+1)},
		"not text": {"c4n4ry\xff"},
	} {
		bad := formerConnection()
		bad.FormerIDs = former
		var refused *ResourceOperationError
		require.ErrorAs(t, ValidateMetadata([]types.Connection{bad}), &refused, name)
		assert.Contains(t, refused.Message, "former", name)
		assert.NotContains(t, refused.Message, "c4n4ry", name)
		native := bad
		c := keysTestController(t, &native)
		_, err := c.LoadConnections(t.Context())
		require.Error(t, err, name)
	}
}

// No more ids and no longer a string than the bounds allow is made while a connection is decoded.
func TestFormerIDsAreBoundedWhileTheyAreDecoded(t *testing.T) {
	for name, body := range map[string]string{
		"many":     `{"formerIds":[` + strings.Repeat(`"a",`, 4096) + `"a"]}`,
		"long":     `{"formerIds":["` + strings.Repeat("c", 1<<20) + `"]}`,
		"not text": `{"formerIds":[1]}`,
		"not list": `{"formerIds":{}}`,
	} {
		var connection types.Connection
		//nolint:musttag // types.Connection owns its established wire field names.
		require.Error(t, json.Unmarshal([]byte(body), &connection), name)
		require.Empty(t, connection.FormerIDs, name)
	}
	var connection types.Connection
	//nolint:musttag // types.Connection owns its established wire field names.
	require.NoError(t, json.Unmarshal([]byte(`{"formerIds":["a","b","c","d"]}`), &connection))
	require.Equal(t, types.FormerIDs{"a", "b", "c", "d"}, connection.FormerIDs)
}

// An effective connection claims what the native connection with its id claims, whatever an override changed: the
// claim is of the id, and not of the client configuration.
func TestAnOverrideKeepsTheClaimOfItsNativeConnection(t *testing.T) {
	ctx := t.Context()
	native := formerConnection()
	c := keysTestController(t, &native)
	loaded, err := c.LoadConnections(ctx)
	require.NoError(t, err)
	want := native.FormerIDs
	require.Equal(t, want, loaded[0].FormerIDs)
	loaded[0].FormerIDs[0] = "changed"
	listed, err := c.ListConnections(ctx)
	require.NoError(t, err)
	require.Equal(t, want, listed[0].FormerIDs, "a caller owns what it was given")

	elsewhere := types.Connection{
		ID: "cluster", Data: map[string]any{"context": "staging"}, FormerIDs: types.FormerIDs{"claimed"},
	}
	elsewhere.SetSensitiveData(map[string]any{"token": "mine"})
	updated, err := c.UpdateConnection(ctx, elsewhere)
	require.NoError(t, err)
	assert.Equal(t, want, updated.FormerIDs, "an override of another configuration")
	got, err := c.GetConnection(ctx, "cluster")
	require.NoError(t, err)
	assert.Equal(t, want, got.FormerIDs)

	require.NoError(t, c.ApplyConnectionOverlay(ctx, ConnectionOverlay{Upserts: []types.Connection{
		{ID: "manual", FormerIDs: types.FormerIDs{"cluster"}},
	}}))
	got, err = c.GetConnection(ctx, "manual")
	require.NoError(t, err)
	assert.Empty(t, got.FormerIDs, "a host claims nothing")

	require.NoError(t, c.ApplyConnectionOverlay(ctx, ConnectionOverlay{DisabledIDs: []string{"cluster"}}))
	listed, err = c.ListConnections(ctx)
	require.NoError(t, err)
	assert.Empty(t, listed, "a disabled native is not listed, under any id")
}

func TestAChangeOfTheClaimAloneDoesNotRestartAClient(t *testing.T) {
	ctx := t.Context()
	native := formerConnection()
	c := keysTestController(t, &native)
	_, err := c.LoadConnections(ctx)
	require.NoError(t, err)
	_, err = c.StartConnection(ctx, "cluster")
	require.NoError(t, err)

	native.FormerIDs = types.FormerIDs{"another"}
	_, err = c.LoadConnections(ctx)
	require.NoError(t, err)
	status, err := c.GetConnectionStatus(ctx, "cluster")
	require.NoError(t, err)
	assert.Equal(t, types.ConnectionStatusConnected, status.Status)
	assert.Equal(t, native.FormerIDs, status.Connection.FormerIDs)
}

func TestTheControllerStatesFormerIDsWhenItIsTold(t *testing.T) {
	cfg := controllerConfig()
	cfg.ConnectionFormerIDs = true
	_, err := NewController(cfg)
	require.Error(t, err, "a claim is of a connection, and there is no lifecycle to list one")

	cfg.Lifecycle = &Lifecycle[string]{
		LoadConnections: func(context.Context) ([]types.Connection, error) { return nil, nil },
		CreateClient:    func(context.Context, types.Connection) (*string, error) { return new(string), nil },
		DestroyClient:   func(context.Context, *string) error { return nil },
	}
	for stated, want := range map[bool]bool{true: true, false: false} {
		cfg.ConnectionFormerIDs = stated
		features, featuresErr := newTestController(t, cfg).Features(t.Context())
		require.NoError(t, featuresErr)
		assert.Equal(t, want, features.Has(FeatureConnectionFormerIDs))
	}
}
