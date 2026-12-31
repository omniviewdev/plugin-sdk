package plugin

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// beforeConnectionClientIDAnnounces is what the client of SDK v0.77.0 announces.
const beforeConnectionClientIDAnnounces = beforeConnectionWaitAnnounces +
	",actionReversedBy,startRefusal,connectionWait,streamWriteProof"

// identifiedConnections is the plugin that most are: a controller, which makes and keeps the clients.
func identifiedConnections(t *testing.T) *resourcev2.Controller[string] {
	t.Helper()
	return connectionsThatCreate(t, func(context.Context) error { return nil })
}

// connectionsThatCreate is identifiedConnections, each client of which is made once create returns.
func connectionsThatCreate(t *testing.T, create func(context.Context) error) *resourcev2.Controller[string] {
	t.Helper()
	return connectionsThatCreateAndCheck(t, create, func(context.Context) error { return nil })
}

// connectionsThatCreateAndCheck is connectionsThatCreate, whose checks answer what check does.
func connectionsThatCreateAndCheck(
	t *testing.T, create, check func(context.Context) error,
) *resourcev2.Controller[string] {
	t.Helper()
	controller, err := resourcev2.NewController(resourcev2.Config[string]{
		Catalog: func(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
			return resourcev2.Catalog{}, nil
		},
		Lifecycle: &resourcev2.Lifecycle[string]{
			LoadConnections: func(context.Context) ([]types.Connection, error) {
				return []types.Connection{{ID: "a"}}, nil
			},
			CreateClient: func(ctx context.Context, _ types.Connection) (*string, error) {
				client := "native"
				return &client, create(ctx)
			},
			DestroyClient: func(context.Context, *string) error { return nil },
			CheckConnection: func(ctx context.Context, c types.Connection, _ *string) (types.ConnectionStatus, error) {
				// The controller keeps the clients, so what a provider says of one is not what is told.
				return types.ConnectionStatus{
					Connection: &c, Status: types.ConnectionStatusUnauthorized, ClientID: "of-the-provider",
				}, check(ctx)
			},
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, controller.Close()) })
	_, err = controller.LoadConnections(t.Context())
	require.NoError(t, err)
	return controller
}

// clientID is the ID that call tells of the connection "a".
func clientID(t *testing.T, call func(context.Context, string) (types.ConnectionStatus, error)) string {
	t.Helper()
	status, err := call(t.Context(), "a")
	require.NoError(t, err)
	return status.ClientID
}

func TestTheAnswersOfAConnectionNameItsClient(t *testing.T) {
	controller := identifiedConnections(t)
	s := grpc.NewServer()
	RegisterServer(s, controller)
	client := NewClient(pipe(t, s))

	require.Empty(t, clientID(t, client.CheckConnection), "there is no client yet")
	require.Empty(t, clientID(t, client.GetConnectionStatus))
	first := clientID(t, client.StartConnection)
	require.NotEmpty(t, first)
	require.Equal(t, first, clientID(t, client.StartConnection))
	require.Equal(t, first, clientID(t, client.CheckConnection))
	// A host whose start answer was lost asks without starting.
	require.Equal(t, first, clientID(t, client.GetConnectionStatus))

	_, err := client.StopConnection(t.Context(), "a")
	require.NoError(t, err)
	require.Empty(t, clientID(t, client.GetConnectionStatus))
	stopped := clientID(t, client.StartConnection)
	require.NotEmpty(t, stopped)
	require.NotEqual(t, first, stopped)

	_, err = controller.UpdateConnection(t.Context(), types.Connection{ID: "a", Data: map[string]any{"server": "b"}})
	require.NoError(t, err)
	changed := clientID(t, client.StartConnection)
	require.NotEmpty(t, changed)
	require.NotEqual(t, stopped, changed)

	// Another name is the same client.
	_, err = controller.UpdateConnection(t.Context(), types.Connection{
		ID: "a", Name: "renamed", Data: map[string]any{"server": "b"},
	})
	require.NoError(t, err)
	require.Equal(t, changed, clientID(t, client.StartConnection))

	// A plugin that started again has other clients.
	require.NotEqual(t, first, clientID(t, identifiedConnections(t).StartConnection))
}

func TestAClientThatIsNotMadeHasNoID(t *testing.T) {
	making, made := make(chan struct{}), make(chan error)
	controller := connectionsThatCreate(t, func(context.Context) error {
		making <- struct{}{}
		return <-made
	})
	s := grpc.NewServer()
	RegisterServer(s, controller)
	client := NewClient(pipe(t, s))

	started := make(chan error)
	go func() {
		status, err := controller.StartConnection(t.Context(), "a")
		assert.Empty(t, status.ClientID)
		started <- err
	}()
	<-making
	require.Empty(t, clientID(t, client.GetConnectionStatus), "the client is being made")
	made <- resourcev2.NewError("UNAVAILABLE", "no")
	require.Error(t, <-started)
	require.Empty(t, clientID(t, client.GetConnectionStatus), "the start failed")
}

func TestStartsAtOnceNameOneClient(t *testing.T) {
	controller := identifiedConnections(t)
	said := make([]string, 16)
	var starts sync.WaitGroup
	for i := range said {
		starts.Go(func() {
			status, err := controller.StartConnection(t.Context(), "a")
			assert.NoError(t, err)
			said[i] = status.ClientID
		})
	}
	starts.Wait()
	require.NotEmpty(t, said[0])
	for _, id := range said {
		require.Equal(t, said[0], id)
	}
}

// A status is decoded strictly, so a host from before the member is sent none.
func TestOnlyAHostThatAnnouncedItIsToldTheClientID(t *testing.T) {
	for name, c := range map[string]struct {
		announced string
		sent      bool
	}{
		"a host from before it": {beforeConnectionClientIDAnnounces, false},
		"a host that reads it":  {"connectionClientId", true},
	} {
		t.Run(name, func(t *testing.T) {
			s := grpc.NewServer()
			RegisterServer(s, identifiedConnections(t))
			conn := pipe(t, s)
			host := rawClient{conn: conn, announced: []string{c.announced}}
			for _, operation := range []string{"start", "check", "state"} {
				out, err := resourcepb.NewResourceProviderClient(conn).Call(
					host.context(t), connectionRequest(operation, "a"))
				require.NoError(t, err)
				data := string(out.GetConnection().GetStatusJson())
				if c.sent {
					require.Contains(t, data, `"clientId":"`)
					continue
				}
				require.NotContains(t, data, "clientId")
			}
		})
	}
}

// What a plugin on another SDK, or on none, could send. The plugin's own server is not asked here.
func TestAClientIDThatIsNotOneIsNotSaid(t *testing.T) {
	longest := strings.Repeat("a", 64)
	for name, c := range map[string]struct {
		sent string
		want string
	}{
		"a plugin from before it": {"", ""},
		"an ID":                   {`,"clientId":"Ab3._-"`, "Ab3._-"},
		"the longest":             {`,"clientId":"` + longest + `"`, longest},
		"one byte more":           {`,"clientId":"` + longest + `a"`, ""},
		"words":                   {`,"clientId":"token of alice"`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			answer := func(context.Context, any, *grpc.UnaryServerInfo, grpc.UnaryHandler) (any, error) {
				status := &resourcepb.ConnectionOutput{
					StatusJson: []byte(`{"connection":{"id":"a"},"status":"CONNECTED","error":"","details":""` + c.sent + `}`),
				}
				return &resourcepb.Response{
					Version: contract.ResourceWire, Result: &resourcepb.Response_Connection{Connection: status},
				}, nil
			}
			s := grpc.NewServer(grpc.UnaryInterceptor(answer))
			RegisterServer(s, newKeyedConnections())
			client := NewClient(pipe(t, s))
			require.Equal(t, c.want, clientID(t, client.StartConnection))
			require.Equal(t, c.want, clientID(t, client.CheckConnection))
			require.Equal(t, c.want, clientID(t, client.GetConnectionStatus))
		})
	}
}
