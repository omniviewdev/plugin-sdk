package resourcev2

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

func targetTestConnection(target string) types.Connection {
	return types.Connection{ID: "cluster", Name: "Cluster", Data: map[string]any{"context": "prod"}, Target: target}
}

// What a connection says it reaches is bounded visible text, and nothing else is admitted.
func TestAConnectionTargetIsBoundedVisibleText(t *testing.T) {
	for name, test := range map[string]struct {
		target string
		ok     bool
	}{
		"not known":      {"", true},
		"a digest":       {"sha256:" + strings.Repeat("a", 64), true},
		"at the bound":   {strings.Repeat("a", types.MaxConnectionTargetBytes), true},
		"too long":       {strings.Repeat("a", types.MaxConnectionTargetBytes+1), false},
		"a space":        {"prod cluster", false},
		"a line break":   {"a\nb", false},
		"beyond ASCII":   {"clüster", false},
		"turns the text": {"a\u202eb", false},
	} {
		t.Run(name, func(t *testing.T) {
			err := ValidateMetadata([]types.Connection{targetTestConnection(test.target)})
			assert.Equal(t, test.ok, err == nil, "%v", err)
			if err != nil && test.target != "" {
				assert.NotContains(t, err.Error(), test.target, "the error holds none of it")
			}
		})
	}
}

// The Target is read from the plugin's configuration, like the keys: a rename keeps it, a host cannot write it, and an
// override that changes the configuration has none.
func TestAnOverrideKeepsTheTargetAsItKeepsTheKeys(t *testing.T) {
	ctx := t.Context()
	native := targetTestConnection("sha256:one")
	c := keysTestController(t, &native)
	_, err := c.LoadConnections(ctx)
	require.NoError(t, err)

	renamed := types.Connection{
		ID: "cluster", Name: "Renamed", Data: map[string]any{"context": "prod"}, Target: "sha256:host",
	}
	updated, err := c.UpdateConnection(ctx, renamed)
	require.NoError(t, err)
	assert.Equal(t, "sha256:one", updated.Target, "a rename keeps what the plugin said, and a host's word is not taken")

	native.Target = "sha256:two"
	_, err = c.LoadConnections(ctx)
	require.NoError(t, err)
	got, err := c.GetConnection(ctx, "cluster")
	require.NoError(t, err)
	assert.Equal(t, "Renamed", got.Name)
	assert.Equal(t, "sha256:two", got.Target, "a refresh gives the renamed connection what it now reaches")

	elsewhere := types.Connection{ID: "cluster", Data: map[string]any{"context": "staging"}, Target: "sha256:two"}
	_, err = c.UpdateConnection(ctx, elsewhere)
	require.NoError(t, err)
	got, err = c.GetConnection(ctx, "cluster")
	require.NoError(t, err)
	assert.Empty(t, got.Target, "another configuration is not known to reach the same")
}

// A client of one system is not kept for another: a Target that changes retires it even when the public configuration
// does not show the change. Not known on either side says nothing.
func TestAChangedTargetIsAnotherClientConfiguration(t *testing.T) {
	for _, test := range []struct {
		before, after string
		same          bool
	}{
		{"sha256:one", "sha256:one", true},
		{"sha256:one", "sha256:two", false},
		{"", "sha256:two", true},
		{"sha256:one", "", true},
	} {
		before, after := targetTestConnection(test.before), targetTestConnection(test.after)
		assert.Equal(t, test.same, SameConnectionClientConfig(before, after), "%q to %q", test.before, test.after)
	}

	native := targetTestConnection("sha256:one")
	destroyed := 0
	cfg := controllerConfig()
	cfg.Lifecycle = &Lifecycle[string]{
		LoadConnections: func(context.Context) ([]types.Connection, error) { return []types.Connection{native}, nil },
		CreateClient:    func(_ context.Context, c types.Connection) (*string, error) { return &c.ID, nil },
		DestroyClient:   func(context.Context, *string) error { destroyed++; return nil },
	}
	c := newTestController(t, cfg)
	_, err := c.LoadConnections(t.Context())
	require.NoError(t, err)
	_, err = c.StartConnection(t.Context(), "cluster")
	require.NoError(t, err)
	native.Target = "sha256:two"
	_, err = c.LoadConnections(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 1, destroyed)
}

// A saved connection, the host's override of a native one with the same configuration, follows what the native one
// reaches: it reports the new Target and its client is retired.
func TestASavedConnectionFollowsTheTargetOfItsNativeConnection(t *testing.T) {
	native := targetTestConnection("sha256:one")
	destroyed := 0
	cfg := controllerConfig()
	cfg.Lifecycle = &Lifecycle[string]{
		LoadConnections: func(context.Context) ([]types.Connection, error) { return []types.Connection{native}, nil },
		CreateClient:    func(_ context.Context, c types.Connection) (*string, error) { return &c.ID, nil },
		DestroyClient:   func(context.Context, *string) error { destroyed++; return nil },
	}
	c := newTestController(t, cfg)
	ctx := t.Context()
	_, err := c.LoadConnections(ctx)
	require.NoError(t, err)
	saved := types.Connection{ID: "cluster", Name: "Saved", Data: map[string]any{"context": "prod"}}
	require.NoError(t, c.ApplyConnectionOverlay(ctx, ConnectionOverlay{Upserts: []types.Connection{saved}}))
	_, err = c.StartConnection(ctx, "cluster")
	require.NoError(t, err)

	native.Target = "sha256:two"
	_, err = c.LoadConnections(ctx)
	require.NoError(t, err)
	got, err := c.GetConnection(ctx, "cluster")
	require.NoError(t, err)
	assert.Equal(t, "Saved", got.Name)
	assert.Equal(t, "sha256:two", got.Target)
	assert.Equal(t, 1, destroyed)
}

// A time in which the Target cannot be read hides no change: the next known one is held against the last known one.
func TestATargetThatWasUnknownInBetweenStillRetiresTheClient(t *testing.T) {
	native := targetTestConnection("sha256:one")
	destroyed := 0
	cfg := controllerConfig()
	cfg.Lifecycle = &Lifecycle[string]{
		LoadConnections: func(context.Context) ([]types.Connection, error) { return []types.Connection{native}, nil },
		CreateClient:    func(_ context.Context, c types.Connection) (*string, error) { return &c.ID, nil },
		DestroyClient:   func(context.Context, *string) error { destroyed++; return nil },
	}
	c := newTestController(t, cfg)
	ctx := t.Context()
	load := func(target string) {
		t.Helper()
		native.Target = target
		_, err := c.LoadConnections(ctx)
		require.NoError(t, err)
	}
	load("sha256:one")
	_, err := c.StartConnection(ctx, "cluster")
	require.NoError(t, err)

	load("")
	load("sha256:one")
	assert.Equal(t, 0, destroyed, "the same system, after a time in which it was not known")

	load("")
	got, err := c.GetConnection(ctx, "cluster")
	require.NoError(t, err)
	assert.Empty(t, got.Target, "what is published stays what the plugin says")
	load("sha256:two")
	assert.Equal(t, 1, destroyed)
}

// A client that was started on a new configuration has no earlier system, so learning its Target retires nothing.
func TestAChangedConfigurationForgetsTheOldTarget(t *testing.T) {
	native := targetTestConnection("sha256:one")
	destroyed := 0
	cfg := controllerConfig()
	cfg.Lifecycle = &Lifecycle[string]{
		LoadConnections: func(context.Context) ([]types.Connection, error) { return []types.Connection{native}, nil },
		CreateClient:    func(_ context.Context, c types.Connection) (*string, error) { return &c.ID, nil },
		DestroyClient:   func(context.Context, *string) error { destroyed++; return nil },
	}
	c := newTestController(t, cfg)
	ctx := t.Context()
	load := func(target string) {
		t.Helper()
		native.Target = target
		_, err := c.LoadConnections(ctx)
		require.NoError(t, err)
	}
	start := func() {
		t.Helper()
		_, err := c.StartConnection(ctx, "cluster")
		require.NoError(t, err)
	}
	load("sha256:one")
	start()

	native.Data = map[string]any{"server": "https://other"}
	load("")
	require.Equal(t, 1, destroyed, "the configuration changed")
	start()
	load("sha256:two")
	assert.Equal(t, 1, destroyed)
}
