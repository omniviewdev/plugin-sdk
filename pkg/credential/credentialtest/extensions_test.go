package credentialtest_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialtest"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
)

// startRegistry mounts a consumer with one slot, binds one lease to it and starts a generation
// which runs take for its sources.
func startRegistry(
	t *testing.T, accepts string, lease credential.Lease, take func(context.Context) error,
	options ...credentialtest.Option,
) *credentialtest.Harness {
	t.Helper()
	h := credentialtest.Mount(t, "images", credential.PluginOpts{
		Slots: []credential.Slot{{Name: "registry", Accepts: []string{accepts}}}}, options...)
	if err := h.Bind(t.Context(), map[string][]credential.Lease{"registry": {lease}}); err != nil {
		t.Fatal("bind failed")
	}
	start := func(create context.Context) (func(), error) { return nil, take(create) }
	if err := h.Start(t.Context(), start); err != nil {
		t.Fatal("start failed")
	}
	return h
}

func getLease(t *testing.T, s credential.Source) error {
	t.Helper()
	lease, err := s.Get(t.Context())
	lease.Wipe()
	return err
}

func origin(t *testing.T, raw string) credential.Claim {
	t.Helper()
	claim, err := credential.Origin(raw)
	if err != nil {
		t.Fatal("not an origin")
	}
	return claim
}

func TestConsumerReportsItsTarget(t *testing.T) {
	want := origin(t, "https://registry.example.test")
	var reporting, plain credential.Source
	var invalid error
	h := startRegistry(t, credential.TypeBearer, bearerLease("token"), func(create context.Context) (err error) {
		if reporting, err = credential.SourceFor(create, "registry", credential.WithTarget(want)); err != nil {
			return err
		}
		if plain, err = credential.SourceFor(create, "registry"); err != nil {
			return err
		}
		other := credential.Claim{Kind: "host", Value: "registry.example.test"} // Not the one kind the vocabulary has.
		_, invalid = credential.SourceFor(create, "registry", credential.WithTarget(other))
		return nil
	})
	if !errors.Is(invalid, credential.ErrInvalidTarget) {
		t.Fatal("a claim of a kind outside the vocabulary was accepted")
	}
	if err := getLease(t, reporting); err != nil {
		t.Fatal("the reporting source could not Get")
	}
	if err := getLease(t, plain); err != nil {
		t.Fatal("the plain source could not Get")
	}
	reports := h.ReportedTargets("registry")
	if len(reports) != 2 || !slices.Equal(reports[0], []credential.Claim{want}) || len(reports[1]) != 0 {
		t.Fatalf("reported targets = %v, want the claim then none", reports)
	}

	if err := h.PinTarget("registry", want); err != nil {
		t.Fatal("pin failed")
	}
	if err := getLease(t, reporting); err != nil {
		t.Fatal("a report equal to the pin was refused")
	}
	err := getLease(t, plain)
	if status.Code(err) != codes.PermissionDenied && !errors.Is(err, credential.ErrAccessRequired) {
		t.Fatalf("a report without the pinned target ended with class %v, want PermissionDenied", status.Code(err))
	}
	if err = h.PinTarget("missing", want); !errors.Is(err, credential.ErrUnknownSlot) {
		t.Fatal("a pin on an undeclared slot was accepted")
	}
}

// A host which did not negotiate credential.target.v1 is never sent a target, and the call proceeds.
func TestConsumerTargetIsNotSentToAHostWithoutTheFeature(t *testing.T) {
	claim := origin(t, "https://registry.example.test")
	var source credential.Source
	h := startRegistry(t, credential.TypeBearer, bearerLease("token"), func(create context.Context) (err error) {
		source, err = credential.SourceFor(create, "registry", credential.WithTarget(claim))
		return err
	}, credentialtest.WithoutFeatures(protocol.FeatureTarget))
	if err := getLease(t, source); err != nil {
		t.Fatal("Get failed against a host without the target feature")
	}
	if reports := h.ReportedTargets("registry"); len(reports) != 1 || len(reports[0]) != 0 {
		t.Fatalf("reported targets = %v, want one empty report", reports)
	}
}

func TestIssuerParametersAndAudience(t *testing.T) {
	audience := []credential.Claim{origin(t, "https://vault.example.test:8200")}
	seen := make(chan string, 4)
	issuer := credential.Issuer{
		ID: "dynamic", Produces: credential.TypeBearer, Revocation: credential.TTLBound,
		Parameters: []credential.Field{{Name: "role", Required: true}, {Name: "namespace"}},
		Discover: credential.OneCandidate("robot", credential.Metadata{
			Type: credential.TypeBearer, IdentityLabel: "Robot"}),
		Issue: func(_ context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
			seen <- r.Parameters["role"] + "/" + r.Parameters["namespace"]
			lease := credential.Issued(credential.Bearer([]byte("token")), credential.Static())
			lease.Target = audience
			return lease, nil
		},
	}
	h := credentialtest.Mount(t, "vault", credential.PluginOpts{Issuers: []credential.Issuer{issuer}})
	ctx := t.Context()
	candidates, err := h.Discover(ctx, "dynamic")
	if err != nil {
		t.Fatal("discover failed")
	}
	issue := func(parameters map[string]string) (credentialtest.IssuerResult, error) {
		return h.Issue(ctx, "dynamic", candidates[0].Key, credentialtest.Attempt{Parameters: parameters})
	}

	result, err := issue(map[string]string{"role": "reader", "namespace": "team-a"})
	if err != nil {
		t.Fatal("issue with valid parameters failed")
	}
	if got := <-seen; got != "reader/team-a" {
		t.Fatalf("the issuer received %q, want the values given", got)
	}
	if got := h.Audience(result); !slices.Equal(got, audience) {
		t.Fatalf("audience = %v, want %v", got, audience)
	}

	refused := map[string]map[string]string{
		"missing required": nil,
		"unknown name":     {"role": "reader", "bogus": "x"},
		"empty value":      {"role": ""},
		"over the limit":   {"role": strings.Repeat("a", 2049)},
		"not one line":     {"role": "a\nb"},
	}
	for name, parameters := range refused {
		if _, err = issue(parameters); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: class %v, want InvalidArgument", name, status.Code(err))
		}
	}
	if n := h.Count(credentialtest.Call{Method: credentialtest.MethodIssue, Issuer: "dynamic"}); n != 1 {
		t.Fatalf("the issuer ran %d times, want 1: refused parameters must not reach it", n)
	}
}

func TestStoredIssuerIDIsReserved(t *testing.T) {
	issuer := func(id string) credential.Issuer {
		return credential.Issuer{
			ID: id, Produces: credential.TypeBearer, Revocation: credential.TTLBound,
			Discover: credential.OneCandidate("robot", credential.Metadata{
				Type: credential.TypeBearer, IdentityLabel: "Robot"}),
			Issue: func(context.Context, credential.IssueRequest) (credential.IssueResult, error) {
				return credential.Issued(credential.Bearer([]byte("token")), credential.Static()), nil
			},
		}
	}
	if _, err := credential.NewManager("vault", credential.PluginOpts{
		Issuers: []credential.Issuer{issuer("stored")}}); err == nil {
		t.Fatal("the reserved issuer ID was registered")
	}
	if _, err := credential.NewManager("vault", credential.PluginOpts{
		Issuers: []credential.Issuer{issuer("vault-token")}}); err != nil {
		t.Fatal("an ordinary issuer ID was refused")
	}
}

func TestAWSCredentialsAreDelivered(t *testing.T) {
	lease := credential.Lease{Type: credential.TypeAWSCredentials, Expiry: credential.Static(),
		Material: credential.AWSCredentials([]byte("AKIAEXAMPLE"), []byte("example-secret"), []byte("example-session"))}
	var source credential.Source
	h := startRegistry(t, credential.TypeAWSCredentials, lease, func(create context.Context) (err error) {
		source, err = credential.SourceFor(create, "registry")
		return err
	})
	got, err := source.Get(t.Context())
	if err != nil {
		t.Fatal("Get failed")
	}
	defer got.Wipe()
	id, secret, session, err := credential.ReadAWSCredentials(got.Material)
	if err != nil || string(id) != "AKIAEXAMPLE" || string(secret) != "example-secret" ||
		string(session) != "example-session" {
		t.Fatal("the delivered AWS credentials differ from the lease")
	}
	incomplete := credential.Lease{Type: credential.TypeAWSCredentials, Expiry: credential.Static(),
		Material: credential.Material{"access_key_id": []byte("AKIAEXAMPLE")}}
	if err = h.Bind(t.Context(), map[string][]credential.Lease{"registry": {incomplete}}); err == nil {
		t.Fatal("a script without the secret access key was accepted")
	}
}
