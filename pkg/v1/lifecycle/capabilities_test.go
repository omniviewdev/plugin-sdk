package lifecycle_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/lifecycle"
)

// A name that is not on the capability list is never published: the service fails to register, so the plugin does not
// start, and the sentence holds no name. "tools" is such a name since its lane was deleted.
func TestAnUnlistedCapabilityIsNeverAnnounced(t *testing.T) {
	for name, caps := range map[string][]string{
		"the retired tools capability": {"resource", "tools"},
		"an invented name":             {"resource", "gadget"},
		"an empty name":                {""},
		"a differently cased name":     {"Resource"},
	} {
		t.Run(name, func(t *testing.T) {
			server := &lifecycle.Server{PluginID: "p", Capabilities: caps}
			err := (&lifecycle.Plugin{Impl: server}).GRPCServer(nil, grpc.NewServer())
			require.ErrorContains(t, err, "unknown capability")
			for _, entry := range caps {
				if entry != "" {
					require.NotContains(t, err.Error(), entry)
				}
			}

			resp, err := server.GetCapabilities(t.Context(), &emptypb.Empty{})
			require.Nil(t, resp)
			require.Equal(t, codes.FailedPrecondition, status.Code(err))
			require.NotContains(t, err.Error(), "gadget")
		})
	}
}

func TestListedCapabilitiesAreAnnounced(t *testing.T) {
	server := &lifecycle.Server{PluginID: "p", Capabilities: capability.Names()}
	require.NoError(t, (&lifecycle.Plugin{Impl: server}).GRPCServer(nil, grpc.NewServer()))
	resp, err := server.GetCapabilities(t.Context(), &emptypb.Empty{})
	require.NoError(t, err)
	require.Equal(t, capability.Names(), resp.GetCapabilities())

	none := &lifecycle.Server{PluginID: "p"}
	require.NoError(t, (&lifecycle.Plugin{Impl: none}).GRPCServer(nil, grpc.NewServer()))
}
