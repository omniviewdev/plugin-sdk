package protocol_test

import (
	"slices"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
)

func extensions() []protocol.Feature {
	return []protocol.Feature{
		protocol.FeatureTarget, protocol.FeatureAudience, protocol.FeatureParameters,
		protocol.FeatureLeaseInputs, protocol.FeatureAWSCredentials, protocol.FeaturePresentation,
		protocol.FeatureRevocationHandle,
	}
}

func roles() []protocol.Feature {
	return []protocol.Feature{
		protocol.FeatureMaterial, protocol.FeatureTypes, protocol.FeatureIssuers,
		protocol.FeatureSlots, protocol.FeatureHostCallback, protocol.FeaturePrompt,
	}
}

func TestExtensionVocabulary(t *testing.T) {
	want := []protocol.Feature{
		"credential.target.v1", "credential.audience.v1", "credential.parameters.v1",
		"credential.lease-inputs.v1", "credential.aws-credentials.v1", "credential.presentation.v1",
		"credential.revocation-handle.v1",
	}
	if !slices.Equal(extensions(), want) {
		t.Fatal("reviewed credential extension vocabulary changed")
	}
}

// An extension is optional like a role it refines: agreed only when both sides name it, never
// required of a peer which predates it, and an unknown name never changes the agreement.
func TestNegotiateExtensionTruthTable(t *testing.T) {
	rows := []featureRow{
		{"neither", false, false, false, refused, omitted, omitted},
		{"local", true, false, false, refused, omitted, omitted},
		{"remote", false, true, false, refused, omitted, omitted},
		{"both", true, true, false, selected, selected, omitted},
		{"neither required", false, false, true, refused, refused, refused},
		{"local required", true, false, true, refused, refused, refused},
		{"remote required", false, true, true, refused, refused, refused},
		{"both required", true, true, true, selected, selected, refused},
	}
	for _, name := range extensions() {
		t.Run(string(name), func(t *testing.T) {
			for _, row := range rows {
				t.Run(row.label, func(t *testing.T) { row.check(t, name, true) })
			}
		})
	}
}

// A peer which predates the extensions names none, and one which offers none is not offered any:
// either way the agreement is the roles both name, in either direction.
func TestNegotiateWithAPeerThatPredatesTheExtensions(t *testing.T) {
	current := append(roles(), extensions()...)
	for _, tc := range []struct {
		name          string
		local, remote []protocol.Feature
	}{
		{"current host, old plugin", current, roles()},
		{"old host, current plugin", roles(), current},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := protocol.Negotiate(contract.CredentialWire, contract.CredentialWire, tc.local, tc.remote, nil)
			want := slices.Clone(roles())
			slices.Sort(want)
			requireAgreement(t, got, err, want)
		})
	}
}
