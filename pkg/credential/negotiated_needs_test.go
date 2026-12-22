package credential //nolint:testpackage // Reads the private rule that says which extensions a declaration needs.

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// A trait that a declaration can need is not negotiated: the host refuses to bind a plugin whose pinned declarations
// need an extension that was not agreed, so a plugin that lists one against a host without it cannot load, and a
// checker that called it a lost feature would pass a plugin that fails. The contract index marks only the traits that
// no declaration needs.
func TestNoExtensionThatADeclarationNeedsIsNegotiated(t *testing.T) {
	inventory := &pb.Inventory{
		Types: []*pb.Type{{Extends: proto.String(cw.AWSCredentials)}},
		Issuers: []*pb.Issuer{{
			Parameters: []*pb.Field{{Name: "role"}},
		}},
	}
	_, needed := extensionsFor(inventory)
	require.ElementsMatch(t, []protocol.Feature{protocol.FeatureAWSCredentials, protocol.FeatureParameters}, needed,
		"the declarations above need both")
	negotiated := protocol.NegotiatedFeatures()
	for _, feature := range needed {
		require.NotContains(t, negotiated, feature, "%s can be needed, so a host without it refuses the plugin", feature)
	}
}
