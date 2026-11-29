package credential //nolint:testpackage // Check the private fixture's pinned host inventory.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

func TestSlotReferencesRequireExactLocalDeclarations(t *testing.T) {
	const missing = registryOwner + ".robot/v3" // Same owner and local name, different version.
	valid := []string{registryType, TypeBasic, registryOther, registryOwner + ".nested.robot/v2", "Acme.robot/v2"}
	for _, tc := range []struct {
		name   string
		slots  []string
		inputs []string
		path   string
	}{
		{"declared-core-and-foreign", valid, valid, ""},
		{"missing-consumer", []string{missing}, valid, "slots[0].accepts[0]"},
		{"missing-input", valid, []string{missing}, "issuers[0].requires[0].accepts[0]"},
		{"consumer-with-alternative", []string{TypeBasic, missing}, valid, "slots[0].accepts[1]"},
		{"input-with-alternative", valid, []string{registryType, missing}, "issuers[0].requires[0].accepts[1]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := registryOptions()
			opts.Slots[0].Accepts, opts.Issuers[0].Requires[0].Accepts = tc.slots, tc.inputs
			local, localErr := NewManager(registryOwner, opts)
			pinned, pinErr := pinSlotInventory(t, registryOwner, opts)
			if tc.path != "" {
				require.Nil(t, local)
				require.ErrorContains(t, localErr, tc.path)
				require.NotContains(t, localErr.Error(), missing)
				require.Equal(t, codes.DataLoss, status.Code(pinErr))
				require.Empty(t, pinned)
				return
			}
			require.NoError(t, localErr)
			require.NoError(t, pinErr)
			require.Equal(t, valid, pinned.Slots[0].Accepts)
			require.Equal(t, valid, pinned.Issuers[0].Requires[0].Accepts)
		})
	}
}

func TestCoreReferencesNeverRequirePluginDeclarations(t *testing.T) {
	// Even an installed plugin named "core" does not own canonical schemas.
	opts := registryOptions()
	opts.Types, opts.Issuers[0].Produces = nil, TypeBasic
	opts.Slots[0].Accepts, opts.Issuers[0].Requires[0].Accepts = []string{TypeBearer}, []string{TypeBasic}
	_, err := NewManager("core", opts)
	require.NoError(t, err)
	_, err = pinSlotInventory(t, "core", opts)
	require.NoError(t, err)
}

func pinSlotInventory(t *testing.T, owner string, opts PluginOpts) (Inventory, error) {
	t.Helper()
	frame, err := authorInventory(opts)
	require.NoError(t, err)
	replace := func(ctx context.Context, in any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		reply, callErr := next(ctx, in)
		if _, ok := reply.(*pb.Inventory); ok && callErr == nil {
			return frame, nil
		}
		return reply, callErr
	}
	clock := timeutil.NewFakeClock()
	normal := testOpts(clock)
	cfg := fixtureConfig{foreign: uncheckedPeer(t, clock, normal), interceptor: replace}
	client := newFixture(t, clock, normal, cfg).client
	_, err = client.Negotiate(t.Context(), []protocol.Feature{protocol.FeatureMaterial, protocol.FeatureSlots})
	require.NoError(t, err)
	return client.Declarations(t.Context(), owner)
}
