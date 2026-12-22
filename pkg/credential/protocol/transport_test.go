package protocol_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
)

func requireAgreement(t *testing.T, got []protocol.Feature, err error, want []protocol.Feature) {
	t.Helper()
	if err != nil || !slices.Equal(got, want) {
		t.Fatal("did not return exactly the expected ordered agreement")
	}
}

func requireRefusal(t *testing.T, got []protocol.Feature, err error, want protocol.NegotiationError) {
	t.Helper()
	var refusal protocol.NegotiationError
	if got != nil || !errors.As(err, &refusal) || refusal != want || err.Error() != want.Error() {
		t.Fatal("did not return a nil agreement and the expected classified refusal")
	}
}

func TestWireVocabulary(t *testing.T) {
	if contract.CredentialWire != 1 {
		t.Fatal("unexpected credential wire cohort")
	}
	got := []protocol.Feature{
		protocol.FeatureMaterial, protocol.FeatureTypes, protocol.FeatureIssuers,
		protocol.FeatureSlots, protocol.FeatureHostCallback, protocol.FeaturePrompt,
	}
	want := []protocol.Feature{
		"credential.material.v1", "credential.types.v1", "credential.issuers.v1",
		"credential.slots.v1", "credential.host-callback.v1", "credential.prompt.v1",
	}
	if !slices.Equal(got, want) {
		t.Fatal("reviewed credential feature vocabulary changed")
	}
}

func TestNegotiateExactCohort(t *testing.T) {
	const version = contract.CredentialWire
	base := []protocol.Feature{protocol.FeatureMaterial}
	versions := []uint32{0, version, version + 1, ^uint32(0)}
	for _, local := range versions {
		for _, remote := range versions {
			got, err := protocol.Negotiate(local, remote, base, base, nil)
			if local == version && remote == version {
				requireAgreement(t, got, err, base)
			} else {
				requireRefusal(t, got, err, protocol.ErrUnsupportedVersion)
			}
		}
	}
	got, err := protocol.Negotiate(version+1, version+1, []protocol.Feature{""}, nil, nil)
	requireRefusal(t, got, err, protocol.ErrUnsupportedVersion)
	got, err = protocol.Negotiate(version, version, nil, nil, nil)
	requireRefusal(t, got, err, protocol.ErrRequiredFeature)
}

type featureOutcome int

const (
	omitted featureOutcome = iota
	selected
	refused
)

type featureRow struct {
	label                   string
	local, remote, required bool
	base, optional, unknown featureOutcome
}

func (row featureRow) check(t *testing.T, name protocol.Feature, known bool) {
	t.Helper()
	baseline, want := protocol.FeatureMaterial, row.optional
	if name == protocol.FeatureMaterial {
		// A mutual role must not stand in for missing material.
		baseline, want = protocol.FeatureSlots, row.base
	} else if !known {
		want = row.unknown
	}
	local, remote := []protocol.Feature{baseline}, []protocol.Feature{baseline}
	var required []protocol.Feature
	if row.local {
		local = append(local, name)
	}
	if row.remote {
		remote = append(remote, name)
	}
	if row.required {
		required = []protocol.Feature{name}
	}
	got, err := protocol.Negotiate(contract.CredentialWire, contract.CredentialWire, local, remote, required)
	if want == refused {
		requireRefusal(t, got, err, protocol.ErrRequiredFeature)
		return
	}
	agreed := []protocol.Feature{baseline}
	if want == selected {
		agreed = append(agreed, name)
		slices.Sort(agreed)
	}
	requireAgreement(t, got, err, agreed)
}

func TestNegotiateFeatureTruthTable(t *testing.T) {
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
	for _, trait := range []struct {
		label string
		name  protocol.Feature
		known bool
	}{
		{"base", protocol.FeatureMaterial, true},
		{"type operations", protocol.FeatureTypes, true},
		{"issuer operations", protocol.FeatureIssuers, true},
		{"consumer slots", protocol.FeatureSlots, true},
		{"backchannel", protocol.FeatureHostCallback, true},
		{"interaction", protocol.FeaturePrompt, true},
		{"future name", "credential.future-role.v1", false},
		{"future trait version", "credential.material.v2", false},
	} {
		t.Run(trait.label, func(t *testing.T) {
			for _, row := range rows {
				t.Run(row.label, func(t *testing.T) { row.check(t, trait.name, trait.known) })
			}
		})
	}
}

func TestNegotiateSetOrderAndOwnership(t *testing.T) {
	const unknown protocol.Feature = "credential.unrecognized.v1"
	local := []protocol.Feature{
		protocol.FeatureTypes, unknown, protocol.FeatureSlots, protocol.FeatureIssuers,
		protocol.FeaturePrompt, protocol.FeatureHostCallback, protocol.FeatureMaterial, unknown,
		protocol.FeatureMaterial,
	}
	remote := []protocol.Feature{
		protocol.FeaturePrompt, protocol.FeatureMaterial, protocol.FeatureTypes, protocol.FeatureHostCallback,
		protocol.FeatureSlots, unknown, protocol.FeatureIssuers, protocol.FeaturePrompt,
	}
	required := []protocol.Feature{
		protocol.FeatureSlots, protocol.FeatureMaterial, protocol.FeatureSlots, protocol.FeaturePrompt,
	}
	originalLocal, originalRemote := slices.Clone(local), slices.Clone(remote)
	originalRequired := slices.Clone(required)
	want := []protocol.Feature{
		protocol.FeatureHostCallback, protocol.FeatureIssuers, protocol.FeatureMaterial,
		protocol.FeaturePrompt, protocol.FeatureSlots, protocol.FeatureTypes,
	}
	got, err := protocol.Negotiate(contract.CredentialWire, contract.CredentialWire, local, remote, required)
	requireAgreement(t, got, err, want)
	got[0] = unknown
	if !slices.Equal(local, originalLocal) || !slices.Equal(remote, originalRemote) ||
		!slices.Equal(required, originalRequired) {
		t.Fatal("agreement changed or aliased an input set")
	}
	slices.Reverse(required)
	got, err = protocol.Negotiate(contract.CredentialWire, contract.CredentialWire, remote, local, required)
	requireAgreement(t, got, err, want)
}

func TestNegotiateFeatureLimits(t *testing.T) {
	base := []protocol.Feature{protocol.FeatureMaterial}
	atLimit := slices.Repeat(base, cw.MaxFeatures)
	t.Run("at limit", func(t *testing.T) {
		got, err := protocol.Negotiate(contract.CredentialWire, contract.CredentialWire, atLimit, atLimit, atLimit)
		requireAgreement(t, got, err, base)
	})
	const unknown protocol.Feature = "credential.future.v1"
	const malformed protocol.Feature = "credential.bad_name.v1"
	oversized := protocol.Feature("credential." + strings.Repeat("a", cw.MaxIDBytes) + ".v1")
	for _, bad := range []struct {
		label string
		list  []protocol.Feature
	}{
		{"over count", append(slices.Clone(atLimit), protocol.FeatureMaterial)},
		{"over name size", []protocol.Feature{protocol.FeatureMaterial, oversized}},
		{"wrong namespace", []protocol.Feature{protocol.FeatureMaterial, "other.material.v1"}},
		{"empty name", []protocol.Feature{protocol.FeatureMaterial, ""}},
		{"malformed before unknown", []protocol.Feature{protocol.FeatureMaterial, malformed, unknown}},
		{"malformed after unknown", []protocol.Feature{protocol.FeatureMaterial, unknown, malformed}},
	} {
		for i, role := range []string{"local", "remote", "required"} {
			t.Run(bad.label+"/"+role, func(t *testing.T) {
				sets := [3][]protocol.Feature{base, base, nil}
				sets[i] = bad.list
				got, err := protocol.Negotiate(contract.CredentialWire, contract.CredentialWire, sets[0], sets[1], sets[2])
				requireRefusal(t, got, err, protocol.ErrInvalidFeatures)
			})
		}
	}
}

func TestRefusalsDoNotEchoPeerData(t *testing.T) {
	const marker = "private-canary"
	const unknown protocol.Feature = "credential." + marker + ".v1"
	advertised := []protocol.Feature{protocol.FeatureMaterial, unknown}
	for _, required := range [][]protocol.Feature{{unknown}, {protocol.Feature(marker)}} {
		got, err := protocol.Negotiate(contract.CredentialWire, contract.CredentialWire, advertised, advertised, required)
		if got != nil || err == nil || strings.Contains(err.Error(), marker) {
			t.Fatal("refusal did not contain only safe diagnostics")
		}
	}
}
