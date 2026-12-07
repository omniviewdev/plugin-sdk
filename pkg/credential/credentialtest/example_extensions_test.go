package credentialtest_test

import (
	"context"
	"fmt"

	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialtest"
)

// mustOrigin builds a target claim: the one kind a consumer may report and an issuer may name, in the form
// the peers compare byte for byte (lowercase host, the port always written).
func mustOrigin(raw string) credential.Claim {
	claim, err := credential.Origin(raw)
	if err != nil {
		panic("not an origin")
	}
	return claim
}

// A consumer reports where it will send the credential, so the host can compare that with the
// target it authorized for the binding. The scripted host records what each Get reported, and can
// act as a host which authorized exactly one target.
func ExampleMount_target() {
	t := newExampleT() // An Example has no *testing.T; in a test, pass your own.
	defer t.Close()
	ctx := t.Context()

	h := credentialtest.Mount(t, "images", credential.PluginOpts{
		Slots: []credential.Slot{{Name: "registry", Accepts: []string{credential.TypeBearer}}}})
	if err := h.Bind(ctx, map[string][]credential.Lease{"registry": {bearerLease("token")}}); err != nil {
		panic(err)
	}
	var source credential.Source
	err := h.Start(ctx, func(create context.Context) (func(), error) {
		var err error
		target := credential.WithTarget(mustOrigin("https://registry.example.test"))
		source, err = credential.SourceFor(create, "registry", target)
		return nil, err
	})
	if err != nil {
		panic(err)
	}

	lease, err := source.Get(ctx)
	if err != nil {
		panic("Get failed")
	}
	lease.Wipe()
	fmt.Println(h.ReportedTargets("registry"))

	// A host which authorized another target refuses this consumer's report.
	if err = h.PinTarget("registry", mustOrigin("https://other.example.test")); err != nil {
		panic(err)
	}
	_, err = source.Get(ctx)
	fmt.Println(status.Code(err))
	// Output:
	// [[{origin https://registry.example.test:443}]]
	// PermissionDenied
}

// An issuer declares the non-secret values a host sets for each issuance, such as a role. The SDK
// checks them against the declaration before the issuer runs; the issuer reads them from the
// request and may name the audience of what it issued, which the harness reports.
func ExampleMount_parameters() {
	t := newExampleT() // An Example has no *testing.T; in a test, pass your own.
	defer t.Close()
	ctx := t.Context()

	issuer := credential.Issuer{
		ID: "service-role", Produces: credential.TypeBearer, Revocation: credential.TTLBound,
		Parameters: []credential.Field{{Name: "role", Required: true}},
		Discover: credential.OneCandidate("service", credential.Metadata{
			Type: credential.TypeBearer, IdentityLabel: "Service role"}),
		Issue: func(_ context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
			lease := credential.Issued(credential.Bearer([]byte("token-for-"+r.Parameters["role"])), credential.Static())
			lease.Target = []credential.Claim{mustOrigin("https://vault.example.test:8200")}
			return lease, nil
		},
	}
	h := credentialtest.Mount(t, "vault", credential.PluginOpts{Issuers: []credential.Issuer{issuer}})
	candidates, err := h.Discover(ctx, "service-role")
	if err != nil {
		panic(err)
	}

	result, err := h.Issue(ctx, "service-role", candidates[0].Key,
		credentialtest.Attempt{Parameters: map[string]string{"role": "reader"}})
	fmt.Println(result.Status, err, h.Audience(result))

	// A call which breaks the declaration is refused before the issuer runs.
	_, err = h.Issue(ctx, "service-role", candidates[0].Key, credentialtest.Attempt{})
	fmt.Println(status.Code(err), h.Count(credentialtest.Call{Method: credentialtest.MethodIssue, Issuer: "service-role"}))
	// Output:
	// ACTIVE <nil> [{origin https://vault.example.test:8200}]
	// InvalidArgument 1
}
