package credential_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/credential"
)

func requireAgreement(t *testing.T, got []credential.Feature, err error, want []credential.Feature) {
	t.Helper()
	if err != nil || !slices.Equal(got, want) {
		t.Fatal("did not return exactly the expected ordered agreement")
	}
}

func requireRefusal(t *testing.T, got []credential.Feature, err error, want credential.NegotiationError) {
	t.Helper()
	var refusal credential.NegotiationError
	if got != nil || !errors.As(err, &refusal) || refusal != want || err.Error() != want.Error() {
		t.Fatal("did not return a nil agreement and the expected classified refusal")
	}
}

func TestWireVocabulary(t *testing.T) {
	if credential.Version != 1 {
		t.Fatal("unexpected credential wire cohort")
	}
	got := []credential.Feature{
		credential.FeatureMaterial, credential.FeatureTypes, credential.FeatureIssuers,
		credential.FeatureSlots, credential.FeatureHostCallback, credential.FeaturePrompt,
	}
	want := []credential.Feature{
		"credential.material.v1", "credential.types.v1", "credential.issuers.v1",
		"credential.slots.v1", "credential.host-callback.v1", "credential.prompt.v1",
	}
	if !slices.Equal(got, want) {
		t.Fatal("reviewed credential feature vocabulary changed")
	}
}

func TestNegotiateExactCohort(t *testing.T) {
	const version = credential.Version
	base := []credential.Feature{credential.FeatureMaterial}
	versions := []uint32{0, version, version + 1, ^uint32(0)}
	for _, local := range versions {
		for _, remote := range versions {
			got, err := credential.Negotiate(local, remote, base, base, nil)
			if local == version && remote == version {
				requireAgreement(t, got, err, base)
			} else {
				requireRefusal(t, got, err, credential.ErrUnsupportedVersion)
			}
		}
	}
	got, err := credential.Negotiate(version+1, version+1, []credential.Feature{""}, nil, nil)
	requireRefusal(t, got, err, credential.ErrUnsupportedVersion)
	got, err = credential.Negotiate(version, version, nil, nil, nil)
	requireRefusal(t, got, err, credential.ErrRequiredFeature)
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

func (row featureRow) check(t *testing.T, name credential.Feature, known bool) {
	t.Helper()
	baseline, want := credential.FeatureMaterial, row.optional
	if name == credential.FeatureMaterial {
		// A mutual role must not stand in for missing material.
		baseline, want = credential.FeatureSlots, row.base
	} else if !known {
		want = row.unknown
	}
	local, remote := []credential.Feature{baseline}, []credential.Feature{baseline}
	var required []credential.Feature
	if row.local {
		local = append(local, name)
	}
	if row.remote {
		remote = append(remote, name)
	}
	if row.required {
		required = []credential.Feature{name}
	}
	got, err := credential.Negotiate(credential.Version, credential.Version, local, remote, required)
	if want == refused {
		requireRefusal(t, got, err, credential.ErrRequiredFeature)
		return
	}
	agreed := []credential.Feature{baseline}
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
		name  credential.Feature
		known bool
	}{
		{"base", credential.FeatureMaterial, true},
		{"type operations", credential.FeatureTypes, true},
		{"issuer operations", credential.FeatureIssuers, true},
		{"consumer slots", credential.FeatureSlots, true},
		{"backchannel", credential.FeatureHostCallback, true},
		{"interaction", credential.FeaturePrompt, true},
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
	const unknown credential.Feature = "credential.unrecognized.v1"
	local := []credential.Feature{
		credential.FeatureTypes, unknown, credential.FeatureSlots, credential.FeatureIssuers,
		credential.FeaturePrompt, credential.FeatureHostCallback, credential.FeatureMaterial, unknown,
		credential.FeatureMaterial,
	}
	remote := []credential.Feature{
		credential.FeaturePrompt, credential.FeatureMaterial, credential.FeatureTypes, credential.FeatureHostCallback,
		credential.FeatureSlots, unknown, credential.FeatureIssuers, credential.FeaturePrompt,
	}
	required := []credential.Feature{
		credential.FeatureSlots, credential.FeatureMaterial, credential.FeatureSlots, credential.FeaturePrompt,
	}
	originalLocal, originalRemote := slices.Clone(local), slices.Clone(remote)
	originalRequired := slices.Clone(required)
	want := []credential.Feature{
		credential.FeatureHostCallback, credential.FeatureIssuers, credential.FeatureMaterial,
		credential.FeaturePrompt, credential.FeatureSlots, credential.FeatureTypes,
	}
	got, err := credential.Negotiate(credential.Version, credential.Version, local, remote, required)
	requireAgreement(t, got, err, want)
	got[0] = unknown
	if !slices.Equal(local, originalLocal) || !slices.Equal(remote, originalRemote) ||
		!slices.Equal(required, originalRequired) {
		t.Fatal("agreement changed or aliased an input set")
	}
	slices.Reverse(required)
	got, err = credential.Negotiate(credential.Version, credential.Version, remote, local, required)
	requireAgreement(t, got, err, want)
}

func TestNegotiateFeatureLimits(t *testing.T) {
	base := []credential.Feature{credential.FeatureMaterial}
	atLimit := slices.Repeat(base, credentialwire.MaxFeatures)
	t.Run("at limit", func(t *testing.T) {
		got, err := credential.Negotiate(credential.Version, credential.Version, atLimit, atLimit, atLimit)
		requireAgreement(t, got, err, base)
	})
	const unknown credential.Feature = "credential.future.v1"
	const malformed credential.Feature = "credential.bad_name.v1"
	oversized := credential.Feature("credential." + strings.Repeat("a", credentialwire.MaxIDBytes) + ".v1")
	for _, bad := range []struct {
		label string
		list  []credential.Feature
	}{
		{"over count", append(slices.Clone(atLimit), credential.FeatureMaterial)},
		{"over name size", []credential.Feature{credential.FeatureMaterial, oversized}},
		{"wrong namespace", []credential.Feature{credential.FeatureMaterial, "other.material.v1"}},
		{"empty name", []credential.Feature{credential.FeatureMaterial, ""}},
		{"malformed before unknown", []credential.Feature{credential.FeatureMaterial, malformed, unknown}},
		{"malformed after unknown", []credential.Feature{credential.FeatureMaterial, unknown, malformed}},
	} {
		for i, role := range []string{"local", "remote", "required"} {
			t.Run(bad.label+"/"+role, func(t *testing.T) {
				sets := [3][]credential.Feature{base, base, nil}
				sets[i] = bad.list
				got, err := credential.Negotiate(credential.Version, credential.Version, sets[0], sets[1], sets[2])
				requireRefusal(t, got, err, credential.ErrInvalidFeatures)
			})
		}
	}
}

func TestRefusalsDoNotEchoPeerData(t *testing.T) {
	const marker = "private-canary"
	const unknown credential.Feature = "credential." + marker + ".v1"
	advertised := []credential.Feature{credential.FeatureMaterial, unknown}
	for _, required := range [][]credential.Feature{{unknown}, {credential.Feature(marker)}} {
		got, err := credential.Negotiate(credential.Version, credential.Version, advertised, advertised, required)
		if got != nil || err == nil || strings.Contains(err.Error(), marker) {
			t.Fatal("refusal did not contain only safe diagnostics")
		}
	}
}
