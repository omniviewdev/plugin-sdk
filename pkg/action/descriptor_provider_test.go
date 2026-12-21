package action_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
)

func providerArm(reason string, operations ...string) *action.Availability {
	return &action.Availability{Reason: reason, Provider: &action.ProviderAccess{Operations: operations}}
}

// A descriptor that declares no provider arm keeps the bytes, the size and the digest it had before the member
// existed, and its encoding never names it.
func TestDescriptorWithoutProviderArmKeepsItsDigest(t *testing.T) {
	golden, err := os.ReadFile("testdata/descriptors.json")
	require.NoError(t, err)
	var decoded []action.Descriptor
	require.NoError(t, json.Unmarshal(golden, &decoded))
	encoded, err := json.Marshal(decoded)
	require.NoError(t, err)
	require.Equal(t, exactJSONValue(t, golden), exactJSONValue(t, encoded))
	require.NotContains(t, string(encoded), `"provider"`)
	var withConditions int
	for _, d := range decoded {
		if d.Availability != nil {
			withConditions++
			require.Nil(t, d.Availability.Provider, d.ID)
		}
	}
	require.NotZero(t, withConditions, "the golden holds a descriptor with conditions")
}

func TestDescriptorProviderArmGolden(t *testing.T) {
	expected := []action.Descriptor{
		{
			ID: "drop", Label: "Drop", Scope: action.ScopeInstance, Effect: action.EffectWrite,
			Availability: providerArm("You cannot drop widgets.", "widgets:Drop", "widgets:Read"),
		},
		{
			ID: "retire", Label: "Retire", Scope: action.ScopeInstance, Effect: action.EffectWrite,
			Availability: &action.Availability{
				Representation: "document",
				When:           []action.Condition{{Field: []string{"spec", "owner"}, Op: action.ConditionPresent}},
				Reason:         "Only owned widgets retire.",
				Provider:       &action.ProviderAccess{Operations: []string{"widgets:Retire"}},
			},
		},
		{
			ID: "list-all", Label: "List all", Scope: action.ScopeType, Effect: action.EffectRead,
			Availability: providerArm("You cannot list widgets.", "widgets:List"),
		},
		{
			ID: "sync", Label: "Sync", Scope: action.ScopeConnection, Effect: action.EffectWrite,
			Availability: providerArm("You cannot sync.", "widgets:Sync"),
		},
	}
	golden, err := os.ReadFile("testdata/descriptors_provider.json")
	require.NoError(t, err)
	var decoded []action.Descriptor
	require.NoError(t, json.Unmarshal(golden, &decoded))
	require.Equal(t, expected, decoded)
	require.NoError(t, action.ValidateCatalog(decoded))

	encoded, err := json.Marshal(expected)
	require.NoError(t, err)
	require.Equal(t, exactJSONValue(t, golden), exactJSONValue(t, encoded))

	for i, want := range []struct {
		digest string
		size   int
	}{
		{"cf1e6c8fc079f643412e2a49bf317b60f681776e1aa875af2a6de85500519f49", 220},
		{"64d9907e2ccd5084f287e67e792c520f41be7a3a410f75578de46fcd70fed996", 292},
		{"98273da256328cf81ce95b293d271486ae52f60d3e370dad44da762c5124088f", 208},
		{"a00a4bcb6fee91bf959ea28fe227fb1c295e7a3cb2ec48e8cb81a591e0f2f8f0", 199},
	} {
		digest, digestErr := action.DescriptorDigest(decoded[i])
		require.NoError(t, digestErr)
		raw, marshalErr := json.Marshal(decoded[i])
		require.NoError(t, marshalErr)
		size, sizeErr := action.DescriptorJSONSize(decoded[i])
		require.NoError(t, sizeErr)
		require.Equal(t, len(raw), size, "the footprint counts the provider member: %s", decoded[i].ID)
		require.Equal(t, want.digest, digest, decoded[i].ID)
		require.Equal(t, want.size, size, decoded[i].ID)
	}
}

func TestDescriptorProviderArmIsPartOfThePinAndClones(t *testing.T) {
	plain := action.Descriptor{ID: "drop", Scope: action.ScopeInstance, Effect: action.EffectWrite}
	before, err := action.DescriptorDigest(plain)
	require.NoError(t, err)
	armed := plain
	armed.Availability = providerArm("You cannot drop widgets.", "widgets:Drop")
	after, err := action.DescriptorDigest(armed)
	require.NoError(t, err)
	require.NotEqual(t, before, after, "a plugin that starts to declare the arm changes the pin of its action")

	clone := armed.Clone()
	require.Equal(t, armed, clone)
	clone.Availability.Provider.Operations[0] = "widgets:Other"
	require.Equal(t, "widgets:Drop", armed.Availability.Provider.Operations[0], "a clone owns its operations")
}

func TestValidateDescriptorProviderArm(t *testing.T) {
	base := func(scope action.Scope, availability *action.Availability) action.Descriptor {
		return action.Descriptor{ID: "drop", Scope: scope, Effect: action.EffectWrite, Availability: availability}
	}
	condition := []action.Condition{{Field: []string{"spec", "owner"}, Op: action.ConditionPresent}}
	nineOperations := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"}
	for _, tc := range []struct {
		name string
		d    action.Descriptor
		ok   bool
	}{
		{"an instance arm", base(action.ScopeInstance, providerArm("No.", "widgets:Drop")), true},
		{"a type arm", base(action.ScopeType, providerArm("No.", "widgets:Drop")), true},
		{"a connection arm", base(action.ScopeConnection, providerArm("No.", "widgets:Drop")), true},
		{"eight operations", base(action.ScopeInstance, providerArm("No.", nineOperations[:8]...)), true},
		{"an operation of 128 bytes", base(action.ScopeInstance, providerArm("No.", strings.Repeat("o", 128))), true},
		{"conditions with the arm", base(action.ScopeInstance, &action.Availability{
			Representation: "document", When: condition, Reason: "No.",
			Provider: &action.ProviderAccess{Operations: []string{"widgets:Drop"}},
		}), true},

		{"a plugin action", base(action.ScopePlugin, providerArm("No.", "widgets:Drop")), false},
		{"an arm with no reason", base(action.ScopeInstance, providerArm("", "widgets:Drop")), false},
		{"a reason over 200 bytes", base(action.ScopeInstance, providerArm(strings.Repeat("r", 201), "a")), false},
		{"nine operations", base(action.ScopeInstance, providerArm("No.", nineOperations...)), false},
		{"no operations", base(action.ScopeInstance, providerArm("No.")), false},
		{"an empty operation", base(action.ScopeInstance, providerArm("No.", "")), false},
		{"an operation of 129 bytes", base(action.ScopeInstance, providerArm("No.", strings.Repeat("o", 129))), false},
		{"conditions on a type action", base(action.ScopeType, &action.Availability{
			Representation: "document", When: condition, Reason: "No.",
			Provider: &action.ProviderAccess{Operations: []string{"widgets:Drop"}},
		}), false},
		{"a representation with no conditions", base(action.ScopeInstance, &action.Availability{
			Representation: "document", Reason: "No.",
			Provider: &action.ProviderAccess{Operations: []string{"widgets:Drop"}},
		}), false},
		{"conditions with no representation", base(action.ScopeInstance, &action.Availability{
			When: condition, Reason: "No.", Provider: &action.ProviderAccess{Operations: []string{"widgets:Drop"}},
		}), false},
		{"no conditions and no arm", base(action.ScopeInstance, &action.Availability{Reason: "No."}), false},
		{"conditions with no arm on a type action", base(action.ScopeType, &action.Availability{
			Representation: "document", When: condition, Reason: "No.",
		}), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := action.Validate(tc.d); (err == nil) != tc.ok {
				t.Fatalf("Validate = %v, want ok = %v", err, tc.ok)
			}
		})
	}
}

func TestDescriptorProviderArmDecodeRefusals(t *testing.T) {
	descriptor := func(availability string) []byte {
		head := `{"id":"drop","scope":"instance","streaming":false,"effect":"write","availability":`
		return []byte(head + availability + `}`)
	}
	var ok action.Descriptor
	require.NoError(t, json.Unmarshal(descriptor(`{"reason":"No.","provider":{"operations":["widgets:Drop"]}}`), &ok))
	for name, availability := range map[string]string{
		"a null provider":           `{"reason":"No.","provider":null}`,
		"a provider that is a flag": `{"reason":"No.","provider":true}`,
		"an unknown provider field": `{"reason":"No.","provider":{"operations":["a"],"role":"x"}}`,
		"no operations member":      `{"reason":"No.","provider":{}}`,
		"null operations":           `{"reason":"No.","provider":{"operations":null}}`,
		"empty operations":          `{"reason":"No.","provider":{"operations":[]}}`,
		"a numeric operation":       `{"reason":"No.","provider":{"operations":[1]}}`,
		"no provider and no when":   `{"reason":"No."}`,
		"an empty when":             `{"reason":"No.","when":[],"provider":{"operations":["a"]}}`,
	} {
		var d action.Descriptor
		require.Error(t, json.Unmarshal(descriptor(availability), &d), name)
	}
}

// An access request carries no delegation, so the arm waits for a decision before it joins a connection owner.
func TestValidateDescriptorProviderArmRefusesAConnectionOwner(t *testing.T) {
	d := action.Descriptor{
		ID: "sync", Scope: action.ScopeConnection, Effect: action.EffectWrite, ConnectionOwner: "widgets",
	}
	require.NoError(t, action.Validate(d), "a connection owner alone is valid")
	d.Availability = providerArm("No.", "widgets:Sync")
	require.Error(t, action.Validate(d))
}
