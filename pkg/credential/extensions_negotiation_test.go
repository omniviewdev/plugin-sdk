package credential //nolint:testpackage // Drives the private transport against independent wire peers.

import (
	"context"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// The features which refine a role. A host which predates them offers the roles alone.
func extensionFeatures() []protocol.Feature {
	return []protocol.Feature{
		protocol.FeatureTarget, protocol.FeatureAudience, protocol.FeatureParameters,
		protocol.FeatureLeaseInputs, protocol.FeatureAWSCredentials, protocol.FeaturePresentation,
		protocol.FeatureRevocationHandle,
	}
}

func currentOffer() []protocol.Feature { return append(testRoles(), extensionFeatures()...) }

// extensionsIn keeps the extension names of an advertisement, sorted.
func extensionsIn(advertised []string) []string {
	var out []string
	for _, name := range advertised {
		if slices.Contains(offered(extensionFeatures()), name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

func sortedNames(features ...protocol.Feature) []string {
	out := offered(features)
	slices.Sort(out)
	return out
}

// A plugin names an extension only to a host which offered it, and only when its declarations are
// something the extension refines. An old host therefore never hears a name it does not know.
func TestPluginNamesAnExtensionOnlyToAHostThatOfferedIt(t *testing.T) {
	clock := timeutil.NewFakeClock()
	full := testOpts(clock)
	full.Issuers[0].Parameters = []Field{{Name: "role", Required: true}}
	consumer := PluginOpts{Slots: []Slot{{Name: "registry", Accepts: []string{TypeBearer}}}}
	issuer := testOpts(clock)
	issuer.Slots = nil
	for _, tc := range []struct {
		name  string
		opts  PluginOpts
		offer []protocol.Feature
		want  []string
	}{
		{"old host", full, testRoles(), nil},
		{"everything offered", full, currentOffer(), sortedNames(extensionFeatures()...)},
		{"consumer slots only", consumer, currentOffer(),
			sortedNames(protocol.FeatureTarget, protocol.FeatureAWSCredentials, protocol.FeaturePresentation)},
		{"issuers only", issuer, currentOffer(), sortedNames(protocol.FeatureAudience, protocol.FeatureParameters,
			protocol.FeatureLeaseInputs, protocol.FeatureAWSCredentials, protocol.FeaturePresentation,
			protocol.FeatureRevocationHandle)},
		{"only what was offered", full, append(testRoles(), protocol.FeatureAudience),
			sortedNames(protocol.FeatureAudience)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, clock, tc.opts, fixtureConfig{})
			reply, err := f.wire.Negotiate(t.Context(),
				&pb.Features{Version: contract.CredentialWire, Features: offered(tc.offer)})
			require.NoError(t, err)
			require.Equal(t, tc.want, extensionsIn(reply.GetFeatures()))
		})
	}
}

func TestDeclarationsUsingAnExtensionNeedItsAgreement(t *testing.T) {
	clock := timeutil.NewFakeClock()
	parameters := testOpts(clock)
	parameters.Issuers[0].Parameters = []Field{{Name: "role", Required: true}}
	cloud := testOpts(clock)
	cloud.Slots = []Slot{{Name: "cloud", Accepts: []string{TypeAWSCredentials}}}
	for _, tc := range []struct {
		name    string
		opts    PluginOpts
		feature protocol.Feature
		check   func(*testing.T, Inventory)
	}{
		{"parameters", parameters, protocol.FeatureParameters, func(t *testing.T, in Inventory) {
			require.Equal(t, []Field{{Name: "role", Required: true}}, in.Issuers[0].Parameters)
		}},
		{"aws credentials", cloud, protocol.FeatureAWSCredentials, func(t *testing.T, in Inventory) {
			require.Equal(t, []string{TypeAWSCredentials}, in.Slots[0].Accepts)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The plugin does not describe itself to a host which could not read the declaration,
			// whether the host asks through the client or sends the frame itself.
			old := newFixture(t, clock, tc.opts, fixtureConfig{})
			agreed, err := old.client.Negotiate(t.Context(), testRoles())
			require.NoError(t, err)
			require.NotContains(t, agreed, tc.feature)
			inventory, err := old.client.Declarations(t.Context(), fixtureOwner)
			require.Equal(t, codes.FailedPrecondition, status.Code(err))
			require.Empty(t, inventory)
			_, err = old.wire.Declarations(t.Context(), versionFrame())
			require.Equal(t, codes.FailedPrecondition, status.Code(err))

			current := newFixture(t, clock, tc.opts, fixtureConfig{})
			agreed, err = current.client.Negotiate(t.Context(), currentOffer())
			require.NoError(t, err)
			require.Contains(t, agreed, tc.feature)
			inventory, err = current.client.Declarations(t.Context(), fixtureOwner)
			require.NoError(t, err)
			tc.check(t, inventory)
		})
	}
}

// A plugin which ignores its agreement and describes itself in full is refused by the host: it
// cannot read what it did not negotiate, and must not guess at it.
func TestHostRefusesDeclarationsBeyondTheAgreement(t *testing.T) {
	clock := timeutil.NewFakeClock()
	parameters := testOpts(clock)
	parameters.Issuers[0].Parameters = []Field{{Name: "role", Required: true}}
	cloud := testOpts(clock)
	cloud.Slots = []Slot{{Name: "cloud", Accepts: []string{TypeAWSCredentials}}}
	for name, opts := range map[string]PluginOpts{"parameters": parameters, "aws credentials": cloud} {
		t.Run(name, func(t *testing.T) {
			peer := uncheckedPeer(t, clock, opts)
			intercept := func(
				ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler,
			) (any, error) {
				if info.FullMethod == pb.CredentialPlugin_Declarations_FullMethodName {
					return proto.CloneOf(peer.manager.inventory), nil
				}
				return next(ctx, in)
			}
			f := newFixture(t, clock, opts, fixtureConfig{foreign: peer, interceptor: intercept})
			_, err := f.client.Negotiate(t.Context(), testRoles())
			require.NoError(t, err)
			inventory, err := f.client.Declarations(t.Context(), fixtureOwner)
			require.Equal(t, codes.DataLoss, status.Code(err))
			require.Empty(t, inventory)
			requireDiscoveryClosed(t, f.client)
		})
	}
}

// An extension a plugin advertises must follow from what it declares, as a role must.
func TestHostRefusesAnExtensionTheDeclarationsDoNotSupport(t *testing.T) {
	clock := timeutil.NewFakeClock()
	consumer := PluginOpts{Slots: []Slot{{Name: "registry", Accepts: []string{TypeBearer}}}}
	for _, tc := range []struct {
		name      string
		advertise protocol.Feature
		code      codes.Code
	}{
		{"audience without issuers", protocol.FeatureAudience, codes.DataLoss},
		{"parameters without issuers", protocol.FeatureParameters, codes.DataLoss},
		{"lease inputs without issuers", protocol.FeatureLeaseInputs, codes.DataLoss},
		{"revocation handle without issuers", protocol.FeatureRevocationHandle, codes.DataLoss},
		{"target with slots", protocol.FeatureTarget, codes.OK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			roles := []protocol.Feature{protocol.FeatureMaterial, protocol.FeatureSlots, protocol.FeatureHostCallback}
			advertised := append(slices.Clone(roles), tc.advertise)
			probe := negotiationProbe{reply: &pb.Features{Version: contract.CredentialWire, Features: offered(advertised)}}
			probe.replace.Store(true)
			f := newFixture(t, clock, consumer, fixtureConfig{foreign: uncheckedPeer(t, clock, consumer),
				interceptor: probe.intercept})
			agreed, err := f.client.Negotiate(t.Context(), advertised)
			require.NoError(t, err)
			require.Contains(t, agreed, tc.advertise)
			_, err = f.client.Declarations(t.Context(), fixtureOwner)
			require.Equal(t, tc.code, status.Code(err))
		})
	}
}

// The reserved issuer ID is refused when a host reads an inventory, not only when a plugin registers.
func TestHostRefusesAnInventoryWithTheReservedIssuerID(t *testing.T) {
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	peer := uncheckedPeer(t, clock, opts)
	intercept := func(ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		out, err := next(ctx, in)
		if inventory, ok := out.(*pb.Inventory); ok && err == nil {
			inventory = proto.CloneOf(inventory)
			inventory.Issuers[0].Id = "stored"
			return inventory, nil
		}
		return out, err
	}
	f := newFixture(t, clock, opts, fixtureConfig{foreign: peer, interceptor: intercept})
	_, err := f.client.Negotiate(t.Context(), testRoles())
	require.NoError(t, err)
	_, err = f.client.Declarations(t.Context(), fixtureOwner)
	require.Equal(t, codes.DataLoss, status.Code(err))
}
