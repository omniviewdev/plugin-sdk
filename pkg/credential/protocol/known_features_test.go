package protocol_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
)

// The known traits are in lexical order, none twice, and each is one that Negotiate agrees on when both peers offer it
// with the material trait: the list the contract index snapshots is the list the transport reads.
func TestKnownFeaturesAreTheOnesNegotiateKnows(t *testing.T) {
	known := protocol.KnownFeatures()
	require.True(t, slices.IsSorted(known))
	require.Len(t, slices.Compact(slices.Clone(known)), len(known))
	agreed, err := protocol.Negotiate(contract.CredentialWire, contract.CredentialWire, known, known, nil)
	require.NoError(t, err)
	require.Equal(t, known, agreed)

	known[0] = "credential.changed.v1"
	require.NotEqual(t, protocol.Feature("credential.changed.v1"), protocol.KnownFeatures()[0])
}

// The negotiated traits are the extensions that a plugin can do without: a host offers the ones it supports and a
// plugin names one only in answer to an offer, and a plugin that lacks one still loads (the target, the audience, the
// lease inputs, the presentation and the revocation handle each fall back to what the first release did). The two
// that a declaration can need (the AWS type and the parameters: the host refuses to bind without them) are not here,
// and neither are the six roles. The list is a copy.
func TestNegotiatedFeaturesAreTheExtensionsAPluginCanDoWithout(t *testing.T) {
	negotiated := protocol.NegotiatedFeatures()
	require.ElementsMatch(t, []protocol.Feature{
		protocol.FeatureTarget, protocol.FeatureAudience, protocol.FeatureLeaseInputs, protocol.FeaturePresentation,
		protocol.FeatureRevocationHandle,
	}, negotiated)
	require.NotContains(t, negotiated, protocol.FeatureAWSCredentials)
	require.NotContains(t, negotiated, protocol.FeatureParameters)
	known := protocol.KnownFeatures()
	for _, trait := range negotiated {
		require.Contains(t, known, trait)
	}
	for _, role := range []protocol.Feature{
		protocol.FeatureMaterial, protocol.FeatureTypes, protocol.FeatureIssuers, protocol.FeatureSlots,
		protocol.FeatureHostCallback, protocol.FeaturePrompt,
	} {
		require.NotContains(t, negotiated, role)
	}
	negotiated[0] = "credential.changed.v1"
	require.NotEqual(t, protocol.Feature("credential.changed.v1"), protocol.NegotiatedFeatures()[0])
}
