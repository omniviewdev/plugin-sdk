package contractgen_test

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/contractgen"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	credentialprotocol "github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// The index says which traits are negotiated, from the code that knows: a trait that a host announces and a plugin
// states only in answer is marked by an item negotiated:trait:<name> beside trait:<name>; a trait that every host is
// told, and every capability, is not. A checker reads this data and never the prefix of the key.
func TestTheIndexMarksTheNegotiatedTraits(t *testing.T) {
	result, err := contractgen.Generate(os.DirFS(moduleRoot(t)))
	require.NoError(t, err)
	keysOf := func(id string) map[string]bool {
		out := map[string]bool{}
		for _, item := range snapshotNamed(t, result, id).Items {
			out[item.Key] = true
		}
		return out
	}

	resource := keysOf("sdk/resource@5")
	for _, feature := range resourcev2.KnownFeatures() {
		marked := resource[contract.NegotiatedKey("trait:"+string(feature))]
		negotiated := false
		for _, candidate := range resourcev2.NegotiatedFeatures() {
			negotiated = negotiated || candidate == feature
		}
		require.Equal(t, negotiated, marked, "resource trait %s", feature)
	}
	credential := keysOf("sdk/credential@1")
	for _, feature := range credentialprotocol.KnownFeatures() {
		marked := credential[contract.NegotiatedKey("trait:"+string(feature))]
		negotiated := false
		for _, candidate := range credentialprotocol.NegotiatedFeatures() {
			negotiated = negotiated || candidate == feature
		}
		require.Equal(t, negotiated, marked, "credential trait %s", feature)
	}

	// A marker is beside the item it marks, in a surface that has traits, and marks a trait and nothing else.
	for _, snapshot := range result.Snapshots {
		items := keysOf(snapshot.ID)
		for key := range items {
			marked, isMarker := strings.CutPrefix(key, contract.NegotiatedKind+":")
			if !isMarker {
				continue
			}
			require.True(t, strings.HasPrefix(marked, "trait:"), "%s marks %s: only a trait is negotiated", snapshot.ID, marked)
			require.True(t, items[marked], "%s marks %s, which it does not have", snapshot.ID, marked)
		}
	}
	for key := range keysOf("sdk/capabilities@1") {
		require.False(t, strings.HasPrefix(key, contract.NegotiatedKind+":"), "a capability is never negotiated: %s", key)
	}
}
