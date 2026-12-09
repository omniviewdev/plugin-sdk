package credentialtest_test

import (
	"context"
	"slices"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialtest"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
)

const loginType = "acme.login/v1"

// acmePlugin declares a type of its own with presentation, an issuer with a parameter and an input, and a
// consumer slot. It is what an author of a plugin writes once the credentials page is to show it well.
func acmePlugin() credential.PluginOpts {
	accept := func(context.Context, credential.Material) error { return nil }
	return credential.PluginOpts{
		Types: []credential.Type{{
			ID: loginType, Extends: credential.TypeBasic, Validate: accept,
			Title: "Acme login", Description: "An account of the Acme service.",
			Category: credential.CategoryLogin, Icon: "lock",
			Groups: []credential.FieldGroup{{Name: "account", Title: "Account"}},
			Fields: []credential.Field{
				{Name: "username", Required: true, Label: "Account name", Group: "account", Order: 1},
				{
					Name: "region", Format: credential.FormatAWSRegion, Label: "Region", Help: "Where the account lives.",
					Placeholder: "us-east-1", Group: "account", Default: "us-east-1", Order: 2,
					Choices: []credential.Choice{{Value: "us-east-1", Label: "US East"}, {Value: "eu-west-1", Label: "EU West"}},
				},
			},
		}},
		Issuers: []credential.Issuer{{
			ID: "session", Produces: credential.TypeBearer, Revocation: credential.TTLBound,
			Title: "Acme session", Description: "A session token for an Acme account.",
			Category: credential.CategoryToken, Icon: "key-round",
			Parameters: []credential.Field{{
				Name: "scope", Required: true, Label: "Scope", Default: "read",
				Choices: []credential.Choice{{Value: "read", Label: "Read only"}, {Value: "write", Label: "Read and write"}},
			}},
			Requires: []credential.Slot{{
				Name: "account", Accepts: []string{loginType}, Title: "Account", Description: "The account to sign in as.",
			}},
			Discover: credential.OneCandidate("session", credential.Metadata{
				Type: credential.TypeBearer, IdentityLabel: "Acme session"}),
			Issue: func(context.Context, credential.IssueRequest) (credential.IssueResult, error) {
				return credential.Issued(credential.Bearer([]byte("token")), credential.Static()), nil
			},
		}},
		Slots: []credential.Slot{{
			Name: "service", Accepts: []string{credential.TypeBearer},
			Title: "Acme service", Description: "The service whose API is called.",
		}},
	}
}

// A plugin's presentation reaches the scripted host, which offers the feature like a current host does.
func TestPresentationReachesTheScriptedHost(t *testing.T) {
	h := credentialtest.Mount(t, "acme", acmePlugin())
	inventory := h.Declarations()

	declared := inventory.Types[0]
	if declared.Title != "Acme login" || declared.Category != credential.CategoryLogin || declared.Icon != "lock" {
		t.Fatal("the type reached the host without its title, category or icon")
	}
	if len(declared.Groups) != 1 || declared.Groups[0].Title != "Account" {
		t.Fatal("the type's groups did not reach the host")
	}
	if got := declared.Fields[1]; got.Label != "Region" || got.Default != "us-east-1" || len(got.Choices) != 2 ||
		got.Group != "account" || got.Order != 2 || got.Placeholder != "us-east-1" || got.Help == "" {
		t.Fatal("a field reached the host without its presentation")
	}
	issuer := inventory.Issuers[0]
	if issuer.Title != "Acme session" || issuer.Parameters[0].Label != "Scope" || len(issuer.Parameters[0].Choices) != 2 ||
		issuer.Requires[0].Title != "Account" {
		t.Fatal("the issuer reached the host without its presentation")
	}
	if inventory.Slots[0].Title != "Acme service" {
		t.Fatal("the slot reached the host without its title")
	}
}

// A plugin which declares presentation still mounts on a host which predates the feature: the host is told
// what a plugin built before the feature declared, and every operation works as before.
func TestPresentationIsOmittedTowardAHostWhichPredatesIt(t *testing.T) {
	h := credentialtest.Mount(t, "acme", acmePlugin(), credentialtest.WithoutFeatures(protocol.FeaturePresentation))
	inventory := h.Declarations()

	if len(inventory.Types) != 1 || inventory.Types[0].ID != loginType || len(inventory.Types[0].Fields) != 2 {
		t.Fatal("the host was not told the type and its fields")
	}
	declared := inventory.Types[0]
	if declared.Title != "" || declared.Description != "" || declared.Category != "" || declared.Icon != "" ||
		len(declared.Groups) != 0 {
		t.Fatal("the type was sent presentation to a host which did not negotiate it")
	}
	for _, f := range slices.Concat(declared.Fields, inventory.Issuers[0].Parameters) {
		if f.Label != "" || f.Help != "" || f.Placeholder != "" || f.Group != "" || f.Default != "" || f.Order != 0 ||
			len(f.Choices) != 0 {
			t.Fatal("a field was sent presentation to a host which did not negotiate it")
		}
	}
	if inventory.Issuers[0].Title != "" || inventory.Issuers[0].Category != "" || inventory.Issuers[0].Requires[0].Title != "" ||
		inventory.Slots[0].Title != "" || inventory.Slots[0].Description != "" {
		t.Fatal("the issuer or a slot was sent presentation to a host which did not negotiate it")
	}
	if !declared.Fields[0].Required || declared.Fields[1].Format != credential.FormatAWSRegion {
		t.Fatal("what is not presentation changed with it")
	}

	// The plugin works: the type validates material, the issuer issues what the host asks for.
	ctx := t.Context()
	material := credential.Material{"username": []byte("alice"), "password": []byte("secret")}
	if err := h.Validate(ctx, loginType, material); err != nil {
		t.Fatal("the type did not validate its material")
	}
	candidates, err := h.Discover(ctx, "session")
	if err != nil {
		t.Fatal("discovery failed")
	}
	if _, err = h.Issue(ctx, "session", candidates[0].Key,
		credentialtest.Attempt{Parameters: map[string]string{"scope": "read"}}); err != nil {
		t.Fatal("the issuer did not issue")
	}
}

// Presentation is no condition of loading: a host which offers nothing at all, not even the features a plugin's
// parameters need, still mounts a plugin which only declares presentation.
func TestAPluginWhichOnlyDeclaresPresentationMountsOnAHostWhichOffersNothing(t *testing.T) {
	opts := acmePlugin()
	opts.Issuers = nil // Parameters would need their own feature.
	h := credentialtest.Mount(t, "acme", opts, credentialtest.WithoutFeatures(protocol.FeatureTarget,
		protocol.FeatureAudience, protocol.FeatureParameters, protocol.FeatureLeaseInputs,
		protocol.FeatureAWSCredentials, protocol.FeaturePresentation))
	if inventory := h.Declarations(); inventory.Types[0].Title != "" || inventory.Slots[0].Title != "" {
		t.Fatal("presentation reached a host which offered nothing")
	}
}

// Each call returns a copy of its own, so a test which edits what it was given cannot change the next answer.
func TestDeclarationsAreCopies(t *testing.T) {
	h := credentialtest.Mount(t, "acme", acmePlugin())
	first := h.Declarations()
	first.Types[0].Title = "changed"
	first.Types[0].Fields[1].Choices[0].Label = "changed"
	first.Types[0].Groups[0].Title = "changed"
	first.Issuers[0].Parameters[0].Choices[0].Label = "changed"
	first.Slots[0].Title = "changed"
	second := h.Declarations()
	if second.Types[0].Title != "Acme login" || second.Types[0].Fields[1].Choices[0].Label != "US East" ||
		second.Types[0].Groups[0].Title != "Account" || second.Issuers[0].Parameters[0].Choices[0].Label != "Read only" ||
		second.Slots[0].Title != "Acme service" {
		t.Fatal("a copy of the declarations changed the next one")
	}
}
