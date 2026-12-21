package credential //nolint:testpackage // Drives the private transport against independent wire peers.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// signInOpts declares one issuer that signs in the plugin's own connections, keyed by connection ID.
func signInOpts() PluginOpts {
	return PluginOpts{Issuers: []Issuer{{
		ID: "login", Produces: TypeBearer, Revocation: TTLBound,
		Interaction: []PromptKind{KindDeviceCode}, SignsIn: true,
		Discover: func(context.Context) ([]Candidate, error) {
			return []Candidate{{Key: "prod", Metadata: Metadata{Type: TypeBearer, IdentityLabel: "prod"}}}, nil
		},
		Issue: func(context.Context, IssueRequest) (IssueResult, error) { return nil, ErrInteractionRequired },
	}}}
}

// presentingOffer is what a host that presents prompts offers.
func presentingOffer() []protocol.Feature { return append(currentOffer(), protocol.FeaturePrompt) }

// A host that presents prompts is told which issuer signs in the plugin's connections.
func TestSignInReachesAHostThatPresentsPrompts(t *testing.T) {
	clock := timeutil.NewFakeClock()
	f := newFixture(t, clock, signInOpts(), fixtureConfig{})
	agreed, err := f.client.Negotiate(t.Context(), presentingOffer())
	require.NoError(t, err)
	require.Contains(t, agreed, protocol.FeaturePrompt)
	inventory, err := f.client.Declarations(t.Context(), fixtureOwner)
	require.NoError(t, err)
	require.True(t, inventory.Issuers[0].SignsIn)
	require.Equal(t, []PromptKind{KindDeviceCode}, inventory.Issuers[0].Interaction)
}

// New plugin, host without prompts: the plugin loads and is described as an ordinary issuer, in the bytes it sends.
func TestSignInIsOmittedTowardAHostWithoutPrompts(t *testing.T) {
	clock := timeutil.NewFakeClock()
	f := newFixture(t, clock, signInOpts(), fixtureConfig{})
	agreed, err := f.client.Negotiate(t.Context(), currentOffer())
	require.NoError(t, err)
	require.NotContains(t, agreed, protocol.FeaturePrompt)
	inventory, err := f.client.Declarations(t.Context(), fixtureOwner)
	require.NoError(t, err, "a plugin whose issuer signs in loads on a host which presents no prompt")
	require.False(t, inventory.Issuers[0].SignsIn)

	wire, err := f.wire.Declarations(t.Context(), versionFrame())
	require.NoError(t, err)
	require.False(t, wire.GetIssuers()[0].GetSignsIn())
	plain := signInOpts()
	plain.Issuers[0].SignsIn = false
	old, err := NewManager(fixtureOwner, plain)
	require.NoError(t, err)
	require.True(t, proto.Equal(old.inventory, wire), "the declarations are those of an issuer that signs nothing in")
}

// A plugin which sends the sign-in to a host that did not negotiate prompts is refused, and nothing is pinned.
func TestHostRefusesSignInBeyondTheAgreement(t *testing.T) {
	clock := timeutil.NewFakeClock()
	hostile := hostileDeclarations(t, clock, signInOpts(), nil)
	agreed, err := hostile.client.Negotiate(t.Context(), currentOffer())
	require.NoError(t, err)
	require.NotContains(t, agreed, protocol.FeaturePrompt)
	for range 2 {
		inventory, declErr := hostile.client.Declarations(t.Context(), fixtureOwner)
		require.Equal(t, codes.DataLoss, status.Code(declErr))
		require.Empty(t, inventory)
	}

	accepting := hostileDeclarations(t, clock, signInOpts(), nil)
	_, err = accepting.client.Negotiate(t.Context(), presentingOffer())
	require.NoError(t, err)
	inventory, err := accepting.client.Declarations(t.Context(), fixtureOwner)
	require.NoError(t, err)
	require.True(t, inventory.Issuers[0].SignsIn)
}

// A host reads the address that carries the code only on the origin of the address it shows; a frame that names
// another is refused before the host service sees it, whatever the plugin's SDK let through.
func TestHostReadsTheCompleteAddressOnlyOnTheVerificationOrigin(t *testing.T) {
	frame := func(complete string) *pb.PromptRequest {
		return &pb.PromptRequest{Version: contract.CredentialWire, OperationId: "attempt", Kind: &pb.PromptRequest_DeviceCode{
			DeviceCode: &pb.DeviceCode{VerificationUri: "https://device.example.test/", UserCode: "ABCD-EFGH",
				VerificationUriComplete: complete}}}
	}
	read, err := readPrompt(frame("https://device.example.test/?user_code=ABCD-EFGH"))
	require.NoError(t, err)
	require.Equal(t, "https://device.example.test/?user_code=ABCD-EFGH", read.(DeviceCodePrompt).VerificationURIComplete)
	read, err = readPrompt(frame(""))
	require.NoError(t, err)
	require.Empty(t, read.(DeviceCodePrompt).VerificationURIComplete)
	for _, elsewhere := range []string{"https://elsewhere.example.test/?user_code=ABCD-EFGH", "https://device.example.test:8443/"} {
		_, err = readPrompt(frame(elsewhere))
		require.Equal(t, codes.InvalidArgument, status.Code(err), elsewhere)
	}
}

// An issuer that signs in connections is asked by a host with nothing but the candidate: it must be able to prompt,
// and take no inputs and no parameters. Both peers refuse one that cannot be served so.
func TestRegistrationRefusesASignInIssuerAHostCannotCall(t *testing.T) {
	for _, tc := range []struct {
		name  string
		apply func(*Issuer)
		wire  func(*pb.Issuer)
	}{
		{"no interaction", func(i *Issuer) { i.Interaction = nil }, func(d *pb.Issuer) { d.InteractionKinds = nil }},
		{"an input", func(i *Issuer) { i.Requires = []Slot{{Name: "cloud", Accepts: []string{TypeOpaque}}} },
			func(d *pb.Issuer) { d.Requires = []*pb.Slot{{Name: "cloud", Accepts: []string{TypeOpaque}}} }},
		{"a parameter", func(i *Issuer) { i.Parameters = []Field{{Name: "role"}} },
			func(d *pb.Issuer) { d.Parameters = []*pb.Field{{Name: "role"}} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := signInOpts()
			tc.apply(&opts.Issuers[0])
			_, err := NewManager(fixtureOwner, opts)
			require.Error(t, err)

			declared := &pb.Issuer{Id: "login", Produces: TypeBearer, RevocationClass: string(TTLBound),
				InteractionKinds: []string{string(KindDeviceCode)}, SignsIn: true}
			tc.wire(declared)
			_, err = managerFromInventory(fixtureOwner,
				&pb.Inventory{Version: contract.CredentialWire, Issuers: []*pb.Issuer{declared}})
			require.Error(t, err, "a host refuses it as well")
		})
	}
	_, err := NewManager(fixtureOwner, signInOpts())
	require.NoError(t, err)
	control := &pb.Issuer{Id: "login", Produces: TypeBearer, RevocationClass: string(TTLBound),
		InteractionKinds: []string{string(KindDeviceCode)}, SignsIn: true}
	_, err = managerFromInventory(fixtureOwner,
		&pb.Inventory{Version: contract.CredentialWire, Issuers: []*pb.Issuer{control}})
	require.NoError(t, err)
}
