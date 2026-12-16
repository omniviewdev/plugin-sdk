package resourcev2

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/link"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

const (
	keysTestOrigin = "https://AB12CD.gr7.us-east-1.eks.amazonaws.com"
	keysTestSPKI   = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
)

func keysTestKeys() []link.ConnectionKey {
	return []link.ConnectionKey{
		{Kind: link.KindHTTPOrigin, Value: keysTestOrigin},
		{Kind: link.KindX509SPKI, Value: keysTestSPKI},
	}
}

func keysTestConnection() types.Connection {
	return types.Connection{
		ID:   "cluster",
		Name: "Cluster",
		Data: map[string]any{"context": "prod"},
		Keys: keysTestKeys(),
	}
}

func keysTestAccounts(n int) []link.ConnectionKey {
	out := make([]link.ConnectionKey, n)
	for i := range out {
		out[i] = link.ConnectionKey{Kind: link.KindAWSAccount, Value: "1234567890" + strconv.Itoa(10+i)}
	}
	return out
}

func TestConnectionKeysIsAFeatureAHostMayAnnounce(t *testing.T) {
	both := FeatureSet{Traits: []Feature{FeatureLinkKeys, FeatureConnectionKeys}}
	require.NoError(t, ValidateFeatures(both))
	assert.Equal(t, "connectionKeys", string(FeatureConnectionKeys))
	require.Error(t, ValidateFeatures(FeatureSet{Traits: []Feature{FeatureConnectionKeys, FeatureConnectionKeys}}))
	require.Error(t, ValidateFeatures(FeatureSet{Traits: []Feature{"connectionkeys"}}))
}

func TestTheKeysOfAConnectionAreCheckedWhereverItsMetadataIs(t *testing.T) {
	lowerOrigin := strings.ToLower(keysTestOrigin)
	require.NoError(t, ValidateMetadata(keysTestConnection()))
	require.NoError(t, ValidateMetadata(types.Connection{ID: "none"}), "a connection needs no keys")

	for name, tc := range map[string]struct {
		keys []link.ConnectionKey
		want string
	}{
		"a kind a plugin adds": {
			keys: append(keysTestKeys(), link.ConnectionKey{Kind: "acme.serial", Value: "1"}),
			want: `key 2 of the connection: the kind "acme.serial" is not a core kind`,
		},
		"a value its kind refuses": {
			keys: []link.ConnectionKey{{Kind: link.KindX509SPKI, Value: "not a digest"}},
			want: `key 0 of the connection: the value is not one that the kind "x509.spki" accepts`,
		},
		"more keys than a connection holds": {
			keys: keysTestAccounts(link.MaxConnectionKeys + 1),
			want: "key 16 is over",
		},
		"one key twice": {
			keys: append(keysTestKeys(), link.ConnectionKey{Kind: link.KindHTTPOrigin, Value: lowerOrigin + ":443"}),
			want: "key 2 of the connection repeats an earlier key",
		},
	} {
		bad := keysTestConnection()
		bad.Keys = tc.keys
		for where, check := range map[string]func() error{
			"a connection": func() error { return ValidateMetadata(bad) },
			"a pointer":    func() error { return ValidateMetadata(&bad) },
			"a list":       func() error { return ValidateMetadata([]types.Connection{keysTestConnection(), bad}) },
			"a status":     func() error { return ValidateMetadata(types.ConnectionStatus{Connection: &bad}) },
			"an overlay": func() error {
				return ValidateConnectionOverlay(ConnectionOverlay{Upserts: []types.Connection{bad}})
			},
		} {
			var refused *ResourceOperationError
			require.ErrorAs(t, check(), &refused, "%s in %s", name, where)
			assert.Equal(t, "INVALID_REQUEST", refused.Code, "%s in %s", name, where)
			assert.Contains(t, refused.Message, tc.want, "%s in %s", name, where)
		}
	}
}

func TestACloneOfAConnectionOwnsItsKeys(t *testing.T) {
	original := keysTestConnection()
	clone := CloneConnection(original)
	require.Equal(t, original.Keys, clone.Keys)

	clone.Keys[0].Value = "https://changed.example"
	assert.Equal(t, keysTestKeys(), original.Keys, "the clone shares no storage with the original")
	assert.Nil(t, CloneConnection(types.Connection{ID: "none"}).Keys, "no keys stay none")
}

func keysTestController(t *testing.T, native *types.Connection) *Controller[string] {
	t.Helper()
	cfg := controllerConfig()
	cfg.Lifecycle = &Lifecycle[string]{
		LoadConnections: func(context.Context) ([]types.Connection, error) { return []types.Connection{*native}, nil },
		CreateClient: func(ctx context.Context, connection types.Connection) (*string, error) {
			client := connection.ID
			return &client, ctx.Err()
		},
		DestroyClient: func(context.Context, *string) error { return nil },
	}
	return newTestController(t, cfg)
}

// The keys of a connection are read from the plugin's configuration, which a host's override of the connection does not
// carry: a connection that the person renames keeps what it reaches, and one that is pointed somewhere else does not
// keep what it reached.
func TestAnOverrideThatKeepsTheConfigurationKeepsTheKeysOfItsNativeConnection(t *testing.T) {
	ctx := context.Background()
	native := keysTestConnection()
	native.SetSensitiveData(map[string]any{"token": "private"})
	c := keysTestController(t, &native)

	loaded, err := c.LoadConnections(ctx)
	require.NoError(t, err)
	require.Len(t, loaded, 1)
	require.Equal(t, keysTestKeys(), loaded[0].Keys)

	loaded[0].Keys[0].Value = "https://changed.example"
	listed, err := c.ListConnections(ctx)
	require.NoError(t, err)
	require.Equal(t, keysTestKeys(), listed[0].Keys, "a caller owns the keys of the list it was given")

	renamed := types.Connection{ID: "cluster", Name: "Renamed", Data: map[string]any{"context": "prod"}}
	updated, err := c.UpdateConnection(ctx, renamed)
	require.NoError(t, err)
	require.Equal(t, keysTestKeys(), updated.Keys)
	assert.Nil(t, updated.GetSensitiveData(), "a rename does not return inherited credentials")
	updated.Keys[0].Value = "https://changed.example"
	got, err := c.GetConnection(ctx, "cluster")
	require.NoError(t, err)
	assert.Equal(t, "Renamed", got.Name)
	assert.Equal(t, keysTestKeys(), got.Keys, "a display edit keeps the keys of the native connection")

	native.Keys = []link.ConnectionKey{{Kind: link.KindAWSAccount, Value: "123456789012"}}
	_, err = c.LoadConnections(ctx)
	require.NoError(t, err)
	got, err = c.GetConnection(ctx, "cluster")
	require.NoError(t, err)
	assert.Equal(t, "Renamed", got.Name)
	assert.Equal(t, native.Keys, got.Keys, "a refresh of discovery gives the renamed connection the keys it now reads")

	elsewhere := types.Connection{ID: "cluster", Name: "Elsewhere", Data: map[string]any{"context": "staging"}}
	_, err = c.UpdateConnection(ctx, elsewhere)
	require.NoError(t, err)
	got, err = c.GetConnection(ctx, "cluster")
	require.NoError(t, err)
	assert.Equal(t, "Elsewhere", got.Name)
	assert.Empty(t, got.Keys, "keys read from another configuration say nothing of this one")
}

func TestFetchedConnectionKeysCannotMoveToAnotherTarget(t *testing.T) {
	for name, edit := range map[string]func(*types.Connection){
		"endpoint": func(c *types.Connection) { c.Data["context"] = "staging" },
		"UID":      func(c *types.Connection) { c.UID = "other" },
		"ID":       func(c *types.Connection) { c.ID = "manual" },
		"private":  func(c *types.Connection) { c.SetSensitiveData(map[string]any{"token": "replacement"}) },
		"clear":    func(c *types.Connection) { c.SetSensitiveData(map[string]any{}) },
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			native := keysTestConnection()
			c := keysTestController(t, &native)
			loaded, err := c.LoadConnections(ctx)
			require.NoError(t, err)
			override := loaded[0]
			edit(&override)

			updated, err := c.UpdateConnection(ctx, override)
			require.NoError(t, err)
			assert.Empty(t, updated.Keys)
			got, err := c.GetConnection(ctx, override.ID)
			require.NoError(t, err)
			assert.Empty(t, got.Keys)

			require.NoError(t, c.ApplyConnectionOverlay(ctx, ConnectionOverlay{Upserts: []types.Connection{override}}))
			got, err = c.GetConnection(ctx, override.ID)
			require.NoError(t, err)
			assert.Empty(t, got.Keys)
			assert.Equal(t, keysTestKeys(), override.Keys, "neither operation edits the caller's snapshot")
		})
	}
}

func TestOverrideKeysFollowDiscoveryAndThePreviousEffectiveTarget(t *testing.T) {
	ctx := t.Context()
	native := keysTestConnection()
	c := keysTestController(t, &native)
	loaded, err := c.LoadConnections(ctx)
	require.NoError(t, err)
	override := loaded[0]
	override.Keys = keysTestAccounts(1)
	require.NoError(t, c.ApplyConnectionOverlay(ctx, ConnectionOverlay{Upserts: []types.Connection{override}}))
	require.NoError(t, c.ApplyConnections(ctx, nil))

	override.Name = "Renamed"
	renamed, err := c.UpdateConnection(ctx, override)
	require.NoError(t, err)
	assert.Equal(t, native.Keys, renamed.Keys, "the previous target's keys win over submitted keys")

	override.Data["context"] = "staging"
	moved, err := c.UpdateConnection(ctx, override)
	require.NoError(t, err)
	assert.Empty(t, moved.Keys, "the previous target no longer matches")

	native.Data["context"] = "staging"
	native.Keys = keysTestAccounts(2)
	refreshed, err := c.LoadConnections(ctx)
	require.NoError(t, err)
	assert.Equal(t, native.Keys, refreshed[0].Keys, "discovery now supplies keys for the new target")
}
