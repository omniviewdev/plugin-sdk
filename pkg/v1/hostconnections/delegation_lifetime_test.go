package hostconnections //nolint:testpackage // Drive the private client against the package's own host service fixture.

import (
	"context"
	"net"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// A bound client serves one owner, one route and one call. It refuses another owner and another route while the
// call runs, and every operation once the call has ended, whoever kept the client and whatever context they pass.
// A refusal reaches no host service, and its words are fixed.
func TestBoundClientServesOneOwnerOneRouteAndOneCall(t *testing.T) {
	listener := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	service := &testService{}
	RegisterServer(server, service)
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()
	conn, err := grpc.NewClient("passthrough:///callback", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }))
	require.NoError(t, err)
	defer conn.Close()
	binding := &Binding{}
	require.NoError(t, binding.Bind(conn))

	route := resourcev2.AccessRoute{Connection: "route"}
	call, end := context.WithCancel(context.Background())
	bound, err := binding.Context(call, "owner", route, []byte("token"))
	require.NoError(t, err)
	client, err := FromContext(bound)
	require.NoError(t, err)
	request := schemaFixtureRequest(route)

	_, err = client.ResolveSchema(bound, "owner", request)
	require.NoError(t, err, "the call's own owner and route are served")
	require.Equal(t, 1, service.resolveCalls)

	other := request
	other.Route.Connection = "other"
	for name, refused := range map[string]func() error{
		"another owner": func() error { _, refusal := client.ResolveSchema(bound, "other", request); return refusal },
		"another route": func() error { _, refusal := client.ResolveSchema(bound, "owner", other); return refusal },
	} {
		require.Equal(t, "INVALID_REQUEST", resourcev2.ErrorCode(refused()), name)
		require.Equal(t, 1, service.resolveCalls, "%s reached the host service", name)
	}

	end() // The call is over.
	for name, ctx := range map[string]context.Context{
		"the call's own context": bound,
		"a fresh context":        context.Background(),
	} {
		_, afterEnd := client.ResolveSchema(ctx, "owner", request)
		require.Equal(t, "DELEGATION_NOT_ACTIVE", resourcev2.ErrorCode(afterEnd), name)
		var classified *resourcev2.ResourceOperationError
		require.ErrorAs(t, afterEnd, &classified)
		require.Equal(t, "The delegated action is not active.", classified.Message, name)
		require.NotContains(t, afterEnd.Error(), "token", name)
		_, afterEnd = client.Catalog(ctx, "owner", resourcev2.CatalogRequest{Route: route})
		require.Equal(t, "DELEGATION_NOT_ACTIVE", resourcev2.ErrorCode(afterEnd), name)
	}
	require.Equal(t, 1, service.resolveCalls, "a call after the end reached the host service")
}
