package plugin

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"google.golang.org/grpc/metadata"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

// A host that predates the member refuses a connection that has it, and with it the whole list.
func TestAnUnpromptedSignInReachesOnlyAHostThatAnnouncedIt(t *testing.T) {
	t.Parallel()

	held := []types.Connection{{ID: "a", Name: "a", UnpromptedSignIn: "sha256:one"}}
	for name, announced := range map[string]bool{"connectionUnpromptedSignIn": true, "connectionSignIn,connectionTarget": false} {
		ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(featureExtensionsMetadata, name))
		sent, err := connectionForHost(ctx, held)
		assert.NoError(t, err)
		assert.Equal(t, announced, sent.([]types.Connection)[0].UnpromptedSignIn != "", name)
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
