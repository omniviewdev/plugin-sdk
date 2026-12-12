package sdk

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

func TestClientPluginContextInterceptorsWriteMetadataProtocolVersion(t *testing.T) {
	const header = "omniview-protocol-version"
	ctx := types.WithPluginContext(t.Context(), &types.PluginContext{RequestID: "request", RequesterID: "requester"})
	ctx = metadata.AppendToOutgoingContext(ctx, header, "1", header, "1")
	ctx = metadata.AppendToOutgoingContext(ctx, "application-header", "keep")
	assertMetadata := func(t *testing.T, got metadata.MD) {
		t.Helper()
		require.Equal(t, []string{"2"}, got.Get(header))
		require.Equal(t, []string{"keep"}, got.Get("application-header"))
	}

	t.Run("unary", func(t *testing.T) {
		var got metadata.MD
		err := ClientPluginContextInterceptor(nil)(ctx, "/test.Service/Unary", nil, nil, nil,
			func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
				got, _ = metadata.FromOutgoingContext(ctx)
				return nil
			})
		require.NoError(t, err)
		assertMetadata(t, got)
	})

	t.Run("stream", func(t *testing.T) {
		var got metadata.MD
		_, err := StreamClientPluginContextInterceptor(nil)(ctx, nil, nil, "/test.Service/Stream",
			func(ctx context.Context, _ *grpc.StreamDesc, _ *grpc.ClientConn, _ string, _ ...grpc.CallOption) (grpc.ClientStream, error) {
				got, _ = metadata.FromOutgoingContext(ctx)
				return nil, nil
			})
		require.NoError(t, err)
		assertMetadata(t, got)
	})
}
