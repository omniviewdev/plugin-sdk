package networker_test

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourceplugin "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/networker"
	networkerpb "github.com/omniviewdev/plugin-sdk/proto/v1/networker"
)

// refusing answers each start of both kinds with one error, from a forwarder or before its tunnel is ready.
func refusing(refusal error, beforeReady bool) *networker.Manager {
	forward := func() (*networker.ForwarderResult, error) {
		if !beforeReady {
			return nil, refusal
		}
		errs := make(chan error, 1)
		errs <- refusal
		return &networker.ForwarderResult{Ready: make(chan struct{}), ErrCh: errs}, nil
	}
	return networker.NewManager(networker.ManagerConfig{}, networker.PluginOpts{
		StaticForwarders: map[string]networker.StaticForwarder{"there": networker.StaticForwarderFunc(func(
			context.Context, *types.PluginContext, networker.StaticPortForwardHandlerOpts,
		) (*networker.ForwarderResult, error) {
			return forward()
		})},
		ResourceForwarders: map[string]networker.ResourceForwarder{"thing": networker.ResourceForwarderFunc(func(
			context.Context, *types.PluginContext, networker.ResourcePortForwardHandlerOpts,
		) (*networker.ForwarderResult, error) {
			return forward()
		})},
	})
}

// dialed is a connection to a plugin with this provider. The interceptor may change what the plugin answers.
func dialed(t *testing.T, provider networker.Provider, answers ...grpc.UnaryServerInterceptor) *grpc.ClientConn {
	t.Helper()
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer(append(resourceplugin.ServerOptions(), grpc.ChainUnaryInterceptor(answers...))...)
	require.NoError(t, (&networker.Plugin{Impl: provider}).GRPCServer(nil, server))
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	connection, err := grpc.NewClient("passthrough:///refusal",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(sdk.ClientPluginContextInterceptor(nil)),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	require.NoError(t, err)
	t.Cleanup(func() { _ = connection.Close() })
	return connection
}

func startOf(kind networker.PortForwardConnectionType) networker.PortForwardSessionOptions {
	options := networker.PortForwardSessionOptions{
		Protocol: networker.PortForwardProtocolTCP, ConnectionType: kind, RemotePort: 80,
		Connection: networker.PortForwardStaticConnection{Address: "there"},
	}
	if kind == networker.PortForwardConnectionTypeResource {
		options.Connection = networker.PortForwardResourceConnection{
			PluginID: "p", ResourceKey: "thing", ResourceID: "one",
		}
	}
	return options
}

func startRefused(
	t *testing.T, connection *grpc.ClientConn, kind networker.PortForwardConnectionType,
) error {
	t.Helper()
	raw, err := (&networker.Plugin{}).GRPCClient(t.Context(), nil, connection)
	require.NoError(t, err)
	client, ok := raw.(*networker.PluginClient)
	require.True(t, ok)
	session, err := client.StartPortForwardSession(
		&types.PluginContext{RequestID: "one", Context: t.Context()}, startOf(kind))
	require.Error(t, err)
	require.Nil(t, session)
	return err
}

func kinds() []networker.PortForwardConnectionType {
	return []networker.PortForwardConnectionType{
		networker.PortForwardConnectionTypeResource, networker.PortForwardConnectionTypeStatic,
	}
}

func TestARefusedStartSaysWhy(t *testing.T) {
	for _, kind := range kinds() {
		for _, beforeReady := range []bool{false, true} {
			for _, reason := range reasons() {
				manager := refusing(&networker.EndError{
					Reason: reason, Err: resourcev2.NewError("UNAVAILABLE", ""),
				}, beforeReady)
				err := startRefused(t, dialed(t, manager), kind)
				var end *networker.EndError
				require.ErrorAs(t, err, &end, "%s, before ready %v", kind, beforeReady)
				require.Equal(t, reason, end.Reason)
				require.Equal(t, "UNAVAILABLE", resourcev2.ErrorCode(err), "its class is as before")
				require.Equal(t, codes.Unavailable, status.Code(err))
			}
		}
	}
}

// A code alone crosses, and only one of the set.
func TestARefusedStartCarriesNoWords(t *testing.T) {
	const words = "Enter WDJB-MJHT at login.test"
	for _, kind := range kinds() {
		for name, refusal := range map[string]error{
			"in the place of a code": &networker.EndError{Reason: words, Err: errors.New(words)},
			"no reason":              &networker.EndError{Err: errors.New(words)},
			"an error of its own":    errors.New(words),
		} {
			err := startRefused(t, dialed(t, refusing(refusal, false)), kind)
			require.NotErrorAs(t, err, new(*networker.EndError), name)
			require.NotContains(t, err.Error(), "WDJB", name)
		}
		err := startRefused(t, dialed(t, refusing(&networker.EndError{
			Reason: networker.ReasonLoginFailed, Err: errors.New(words),
		}, false)), kind)
		require.ErrorAs(t, err, new(*networker.EndError))
		require.NotContains(t, err.Error(), "WDJB")
	}
}

// What a plugin on a later SDK, or one that does not use this SDK, could send.
func TestAReasonOfARefusalThatIsNotKnownSaysNothing(t *testing.T) {
	const domain = "omniview.sdk.networker.v1"
	for name, details := range map[string][]*errdetails.ErrorInfo{
		"a later code":         {{Domain: domain, Reason: "LATER"}},
		"words":                {{Domain: domain, Reason: "Enter WDJB-MJHT"}},
		"of another domain":    {{Domain: "omniview.other", Reason: "TARGET_DELETED"}},
		"the first one counts": {{Domain: domain, Reason: "LATER"}, {Domain: domain, Reason: "TARGET_DELETED"}},
	} {
		t.Run(name, func(t *testing.T) {
			answer := func(context.Context, any, *grpc.UnaryServerInfo, grpc.UnaryHandler) (any, error) {
				refused := status.New(codes.Unavailable, "refused")
				for _, detail := range details {
					with, err := refused.WithDetails(detail)
					if err != nil {
						return nil, err
					}
					refused = with
				}
				return nil, refused.Err()
			}
			err := startRefused(t, dialed(t, refusing(nil, false), answer), networker.PortForwardConnectionTypeStatic)
			require.NotErrorAs(t, err, new(*networker.EndError))
			require.Equal(t, codes.Unavailable, status.Code(err))
			require.NotContains(t, err.Error(), "WDJB")
		})
	}
}

// A host from before it is told what it always was: the class, and no detail more.
func TestOnlyACallerThatAnnouncesItIsToldWhyAStartIsRefused(t *testing.T) {
	connection := dialed(t, refusing(&networker.EndError{
		Reason: networker.ReasonTargetScaledToZero, Err: resourcev2.NewError("UNAVAILABLE", ""),
	}, false))
	options := startOf(networker.PortForwardConnectionTypeStatic)
	wire, err := options.ToProto()
	require.NoError(t, err)
	_, err = networkerpb.NewNetworkerPluginClient(connection).StartPortForwardSession(t.Context(), wire)
	require.Equal(t, codes.Unavailable, status.Code(err))
	details := status.Convert(err).Details()
	require.Len(t, details, 1)
	info, ok := details[0].(*errdetails.ErrorInfo)
	require.True(t, ok)
	require.Equal(t, "UNAVAILABLE", info.GetReason())
}

// The client would drop them too. They must not reach it: this reads what the plugin sent.
func TestWordsInThePlaceOfACodeStayInThePlugin(t *testing.T) {
	const words = "Enter WDJB-MJHT at login.test"
	for _, kind := range kinds() {
		var sent error
		plugin := func(
			ctx context.Context, request any, _ *grpc.UnaryServerInfo, handle grpc.UnaryHandler,
		) (any, error) {
			answer, err := handle(ctx, request)
			sent = err
			return answer, err
		}
		refusal := &networker.EndError{Reason: words, Err: errors.New(words)}
		_ = startRefused(t, dialed(t, refusing(refusal, false), plugin), kind)
		require.Error(t, sent)
		frame, err := proto.Marshal(status.Convert(sent).Proto())
		require.NoError(t, err)
		require.NotContains(t, string(frame), "WDJB")
		require.NotContains(t, string(frame), "omniview.sdk.networker.v1")
	}
}
