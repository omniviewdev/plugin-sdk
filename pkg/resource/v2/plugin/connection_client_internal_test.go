package plugin

import (
	"context"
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

// beforeConnectionClientAnnounces is what the client of SDK v0.77.0 announces.
const beforeConnectionClientAnnounces = beforeConnectionWaitAnnounces +
	",actionReversedBy,startRefusal,connectionWait,streamWriteProof"

// startedConnections is the plugin that most are: a controller, which makes and keeps the clients.
func startedConnections(t *testing.T) *resourcev2.Controller[string] {
	t.Helper()
	controller, err := resourcev2.NewController(resourcev2.Config[string]{
		Catalog: func(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
			return resourcev2.Catalog{}, nil
		},
		Lifecycle: &resourcev2.Lifecycle[string]{
			LoadConnections: func(context.Context) ([]types.Connection, error) {
				return []types.Connection{{ID: "a"}}, nil
			},
			CreateClient: func(context.Context, types.Connection) (*string, error) {
				client := "native"
				return &client, nil
			},
			DestroyClient: func(context.Context, *string) error { return nil },
			CheckConnection: func(_ context.Context, c types.Connection, _ *string) (types.ConnectionStatus, error) {
				// A provider that says it of a check says nothing: a check makes no client.
				return types.ConnectionStatus{
					Connection: &c, Status: types.ConnectionStatusConnected, Client: types.ConnectionClientNew,
				}, nil
			},
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, controller.Close()) })
	_, err = controller.LoadConnections(t.Context())
	require.NoError(t, err)
	return controller
}

func TestAStartSaysWhetherItMadeTheClient(t *testing.T) {
	s := grpc.NewServer()
	RegisterServer(s, startedConnections(t))
	client := NewClient(pipe(t, s))
	start := func() types.ConnectionClient {
		t.Helper()
		status, err := client.StartConnection(t.Context(), "a")
		require.NoError(t, err)
		require.Equal(t, types.ConnectionStatusConnected, status.Status)
		return status.Client
	}

	require.Equal(t, types.ConnectionClientNew, start())
	require.Equal(t, types.ConnectionClientRunning, start())
	for _, call := range []func(context.Context, string) (types.ConnectionStatus, error){
		client.CheckConnection, client.GetConnectionStatus,
	} {
		status, err := call(t.Context(), "a")
		require.NoError(t, err)
		require.Empty(t, status.Client)
	}
	_, err := client.StopConnection(t.Context(), "a")
	require.NoError(t, err)
	require.Equal(t, types.ConnectionClientNew, start())
}

func TestStartsAtOnceMakeOneClient(t *testing.T) {
	controller := startedConnections(t)
	said := make([]types.ConnectionClient, 16)
	var starts sync.WaitGroup
	for i := range said {
		starts.Go(func() {
			status, err := controller.StartConnection(t.Context(), "a")
			assert.NoError(t, err)
			said[i] = status.Client
		})
	}
	starts.Wait()
	made := 0
	for _, client := range said {
		if client == types.ConnectionClientNew {
			made++
			continue
		}
		require.Equal(t, types.ConnectionClientRunning, client)
	}
	require.Equal(t, 1, made)
}

// A status is decoded strictly, so a host from before the member is sent none.
func TestOnlyAHostThatAnnouncedItIsToldOfTheClient(t *testing.T) {
	for name, c := range map[string]struct {
		announced string
		sent      bool
	}{
		"a host from before it": {beforeConnectionClientAnnounces, false},
		"a host that reads it":  {"connectionClient", true},
	} {
		t.Run(name, func(t *testing.T) {
			s := grpc.NewServer()
			RegisterServer(s, startedConnections(t))
			conn := pipe(t, s)
			host := rawClient{conn: conn, announced: []string{c.announced}}
			out, err := resourcepb.NewResourceProviderClient(conn).Call(host.context(t), connectionRequest("start", "a"))
			require.NoError(t, err)
			data := string(out.GetConnection().GetStatusJson())
			if c.sent {
				require.Contains(t, data, `"client":"NEW"`)
				return
			}
			require.NotContains(t, data, `"client"`)
		})
	}
}

// What a plugin on another SDK, or on none, could send. The plugin's own server is not asked here.
func TestAClientThatIsNotSaidOrNotKnownIsNotSaid(t *testing.T) {
	for name, c := range map[string]struct {
		operation string
		sent      string
		want      types.ConnectionClient
	}{
		"a plugin from before it": {"start", "", ""},
		"a new client":            {"start", `,"client":"NEW"`, types.ConnectionClientNew},
		"a running one":           {"start", `,"client":"RUNNING"`, types.ConnectionClientRunning},
		"a later code":            {"start", `,"client":"LATER"`, ""},
		"of a check":              {"check", `,"client":"NEW"`, ""},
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
			call := client.StartConnection
			if c.operation == "check" {
				call = client.CheckConnection
			}
			got, err := call(t.Context(), "a")
			require.NoError(t, err)
			require.Equal(t, c.want, got.Client)
		})
	}
}
