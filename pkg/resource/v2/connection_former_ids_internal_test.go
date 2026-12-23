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
		"many":                  `{"formerIds":[` + strings.Repeat(`"a",`, 4096) + `"a"]}`,
		"long":                  `{"formerIds":["` + strings.Repeat("c", 1<<20) + `"]}`,
		"not text":              `{"formerIds":[1]}`,
		"not list":              `{"formerIds":{}}`,
		"an id over the bound":  `{"formerIds":["` + strings.Repeat("c", ident.MaxConnectionIDBytes+1) + `"]}`,
		"an empty id":           `{"formerIds":[""]}`,
		"a null id":             `{"formerIds":[null]}`,
		"an id that is no text": "{\"formerIds\":[\"a\xff\"]}",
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

// The source of a connection that a host overrides may stop being listed while the plugin still states the trait: its
// claim stays, as its credentials do, until the source is listed again and claims otherwise.
func TestAnOverrideKeepsItsClaimWhenItsSourceIsNoLongerListed(t *testing.T) {
	ctx := t.Context()
	native := formerConnection()
	listed := []types.Connection{native}
	cfg := controllerConfig()
	cfg.ConnectionFormerIDs = true
	cfg.Lifecycle = &Lifecycle[string]{
		LoadConnections: func(context.Context) ([]types.Connection, error) { return listed, nil },
		CreateClient:    func(context.Context, types.Connection) (*string, error) { return new(string), nil },
		DestroyClient:   func(context.Context, *string) error { return nil },
	}
	c := newTestController(t, cfg)
	_, err := c.LoadConnections(ctx)
	require.NoError(t, err)
	mine := types.Connection{ID: "cluster", Name: "Mine", Data: map[string]any{"context": "prod"}}
	_, err = c.UpdateConnection(ctx, mine)
	require.NoError(t, err)

	listed = nil
	for range 2 {
		loaded, loadErr := c.LoadConnections(ctx)
		require.NoError(t, loadErr)
		require.Len(t, loaded, 1)
		assert.Equal(t, native.FormerIDs, loaded[0].FormerIDs)
	}

	native.FormerIDs = nil
	listed = []types.Connection{native}
	loaded, err := c.LoadConnections(ctx)
	require.NoError(t, err)
	assert.Empty(t, loaded[0].FormerIDs, "a listed source that claims nothing wins")
}

// A kubeconfig's author chooses the names, so an id that says nothing is left out and refuses nothing: the own id of
// the connection, and an id given twice.
func TestTheControllerLeavesOutTheOwnIDAndARepeatedOne(t *testing.T) {
	ctx := t.Context()
	native := keysTestConnection()
	native.FormerIDs = types.FormerIDs{"cluster", "old", "old"}
	alone := types.Connection{ID: "alone", FormerIDs: types.FormerIDs{"alone"}}
	cfg := controllerConfig()
	cfg.Lifecycle = &Lifecycle[string]{
		LoadConnections: func(context.Context) ([]types.Connection, error) {
			return []types.Connection{native, alone}, nil
		},
		CreateClient:  func(context.Context, types.Connection) (*string, error) { return new(string), nil },
		DestroyClient: func(context.Context, *string) error { return nil },
		CheckConnection: func(_ context.Context, connection types.Connection, _ *string) (types.ConnectionStatus, error) {
			connection.FormerIDs = native.FormerIDs
			return types.ConnectionStatus{Connection: &connection, Status: types.ConnectionStatusConnected}, nil
		},
	}
	c := newTestController(t, cfg)
	loaded, err := c.LoadConnections(ctx)
	require.NoError(t, err)
	require.Empty(t, loaded[0].FormerIDs)
	require.Equal(t, types.FormerIDs{"old"}, loaded[1].FormerIDs)
	_, err = c.StartConnection(ctx, "cluster")
	require.NoError(t, err)
	status, err := c.CheckConnection(ctx, "cluster")
	require.NoError(t, err)
	require.Equal(t, types.FormerIDs{"old"}, status.Connection.FormerIDs)
	assert.Equal(t, types.FormerIDs{"cluster", "old", "old"}, native.FormerIDs, "the plugin's own list is not edited")
}
