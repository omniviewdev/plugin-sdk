package plugin

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

// A host that predates the member refuses a connection that has it, and with it the whole list.
func TestAnUnpromptedSignInReachesOnlyAHostThatAnnouncedIt(t *testing.T) {
	t.Parallel()

	held := []types.Connection{{ID: "a", Name: "a", UnpromptedSignIn: "sha256:one"}}
	for name, announced := range map[string]bool{
		"connectionUnpromptedSignIn": true, "connectionSignIn,connectionTarget": false,
	} {
		ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(featureExtensionsMetadata, name))
		sent, err := connectionForHost(ctx, held)
		require.NoError(t, err)
		list, ok := sent.([]types.Connection)
		require.True(t, ok, name)
		assert.Equal(t, announced, list[0].UnpromptedSignIn != "", name)
	}
	assert.Equal(t, "sha256:one", held[0].UnpromptedSignIn, "the plugin keeps what it holds")
	assert.Contains(t, resourcev2.KnownFeatures(), resourcev2.FeatureConnectionUnpromptedSignIn)
}

func TestAnUnpromptedSignInIsBoundedVisibleText(t *testing.T) {
	t.Parallel()

	for key, ok := range map[string]bool{
		"": true, "sha256:one": true, "two words": false, "a\u202eb": false,
		string(make([]byte, types.MaxUnpromptedSignInBytes+1)): false,
	} {
		err := resourcev2.ValidateMetadata(types.Connection{ID: "a", Name: "a", UnpromptedSignIn: key})
		assert.Equal(t, ok, err == nil, "%q", key)
	}
}

// Through the client itself: a host that announces the duty is told it, and another is not.
func TestAClientIsToldOfASharedSignInOnlyWhereItAsked(t *testing.T) {
	t.Parallel()

	for name, asked := range map[string]bool{"a host that asked": true, "a host that asked only for targets": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			provider := newKeyedConnections()
			for i := range provider.list {
				provider.list[i].UnpromptedSignIn = "sha256:one"
			}
			s := grpc.NewServer()
			RegisterServer(s, provider)
			client := NewClient(pipe(t, s))
			client.Announce(resourcev2.FeatureConnectionTarget)
			if asked {
				client.Announce(resourcev2.FeatureConnectionUnpromptedSignIn)
			}
			said := func(connection types.Connection) bool { return connection.UnpromptedSignIn != "" }

			loaded, err := client.LoadConnections(t.Context())
			require.NoError(t, err)
			require.NotEmpty(t, loaded)
			assert.Equal(t, asked, said(loaded[0]), "load")
			listed, err := client.ListConnections(t.Context())
			require.NoError(t, err)
			assert.Equal(t, asked, said(listed[0]), "list")
			got, err := client.GetConnection(t.Context(), "a")
			require.NoError(t, err)
			assert.Equal(t, asked, said(got), "get")
			status, err := client.StartConnection(t.Context(), "a")
			require.NoError(t, err)
			require.NotNil(t, status.Connection)
			assert.Equal(t, asked, said(*status.Connection), "status")
		})
	}
}
