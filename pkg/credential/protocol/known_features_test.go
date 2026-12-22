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

// The negotiated traits are the extensions of the first release: a host offers the ones it supports and a plugin names
// one only in answer to an offer. The six roles are not negotiated, and the list is a copy.
func TestNegotiatedFeaturesAreTheExtensions(t *testing.T) {
	negotiated := protocol.NegotiatedFeatures()
	require.ElementsMatch(t, []protocol.Feature{
		protocol.FeatureTarget, protocol.FeatureAudience, protocol.FeatureParameters, protocol.FeatureLeaseInputs,
		protocol.FeatureAWSCredentials, protocol.FeaturePresentation, protocol.FeatureRevocationHandle,
	}, negotiated)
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
