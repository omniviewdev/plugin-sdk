package plugin

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// beforeConnectionWaitAnnounces is what the client of SDK v0.75.0 announces.
const beforeConnectionWaitAnnounces = beforeConditionsWithoutStatusAnnounces +
	",conditionsWithoutStatus,deletesContents,sessionProgress,typePlural,actionAgentOnly"

const loginWords = "Enter WDJB-MJHT at login.test"

// waitingConnections answers each status as it is told.
type waitingConnections struct {
	*keyedConnections

	answer types.ConnectionStatus
}

func (p *waitingConnections) told(id string) (types.ConnectionStatus, error) {
	status, err := p.status(id, p.answer.Status)
	status.WaitsFor, status.Details = p.answer.WaitsFor, p.answer.Details
	return status, err
}

func (p *waitingConnections) StartConnection(_ context.Context, id string) (types.ConnectionStatus, error) {
	return p.told(id)
}

func (p *waitingConnections) CheckConnection(_ context.Context, id string) (types.ConnectionStatus, error) {
	return p.told(id)
}

func (p *waitingConnections) GetConnectionStatus(_ context.Context, id string) (types.ConnectionStatus, error) {
	return p.told(id)
}

func waiting(t *testing.T, answer types.ConnectionStatus) *grpc.ClientConn {
	t.Helper()
	s := grpc.NewServer()
	RegisterServer(s, &waitingConnections{keyedConnections: newKeyedConnections(), answer: answer})
	return pipe(t, s)
}

func TestAStatusSaysThatItWaitsForALogin(t *testing.T) {
	pending := types.ConnectionStatus{
		Status: types.ConnectionStatusPending, Details: "Any words", WaitsFor: types.ConnectionWaitsForLogin,
	}
	for name, c := range map[string]struct {
		answer types.ConnectionStatus
		want   types.ConnectionWait
	}{
		"a login":            {pending, types.ConnectionWaitsForLogin},
		"nothing":            {types.ConnectionStatus{Status: types.ConnectionStatusPending}, ""},
		"words in its place": {types.ConnectionStatus{Status: types.ConnectionStatusPending, WaitsFor: loginWords}, ""},
		"what is no text":    {types.ConnectionStatus{Status: types.ConnectionStatusPending, WaitsFor: "\xff"}, ""},
		"one that does not wait": {types.ConnectionStatus{
			Status: types.ConnectionStatusUnauthorized, WaitsFor: types.ConnectionWaitsForLogin,
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			client := NewClient(waiting(t, c.answer))
			for _, call := range []func(context.Context, string) (types.ConnectionStatus, error){
				client.StartConnection, client.CheckConnection,
			} {
				got, err := call(t.Context(), "a")
				require.NoError(t, err)
				require.Equal(t, c.want, got.WaitsFor)
				require.Equal(t, c.answer.Status, got.Status)
				require.Equal(t, c.answer.Details, got.Details)
			}
		})
	}
}

// A status is decoded strictly, so a host from before the member is sent none, and no host words.
func TestOnlyAHostThatAnnouncedItIsToldWhatAStatusWaitsFor(t *testing.T) {
	for name, c := range map[string]struct {
		announced string
		waits     types.ConnectionWait
		sent      bool
	}{
		"a host from before it":  {beforeConnectionWaitAnnounces, types.ConnectionWaitsForLogin, false},
		"a host that reads it":   {"connectionWait", types.ConnectionWaitsForLogin, true},
		"and is never told more": {"connectionWait", loginWords, false},
	} {
		t.Run(name, func(t *testing.T) {
			conn := waiting(t, types.ConnectionStatus{Status: types.ConnectionStatusPending, WaitsFor: c.waits})
			host := rawClient{conn: conn, announced: []string{c.announced}}
			for _, operation := range []string{"start", "check", "state"} {
				out, err := resourcepb.NewResourceProviderClient(conn).Call(
					host.context(t), connectionRequest(operation, "a"))
				require.NoError(t, err)
				data := out.GetConnection().GetStatusJson()
				require.NotContains(t, string(data), "WDJB")
				if c.sent {
					require.Contains(t, string(data), `"waitsFor":"LOGIN"`)
					continue
				}
				require.NotContains(t, string(data), "waitsFor")
			}
		})
	}
}

// What a plugin on a later SDK, or on none, could send. The plugin's own server is not asked here.
func TestAWaitThatIsNotKnownIsNotSaid(t *testing.T) {
	for name, c := range map[string]struct {
		sent string
		want types.ConnectionWait
	}{
		"a login":                {`"status":"PENDING","waitsFor":"LOGIN"`, types.ConnectionWaitsForLogin},
		"a later code":           {`"status":"PENDING","waitsFor":"LATER"`, ""},
		"words":                  {`"status":"PENDING","waitsFor":"` + loginWords + `"`, ""},
		"one that does not wait": {`"status":"CONNECTED","waitsFor":"LOGIN"`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			answer := func(context.Context, any, *grpc.UnaryServerInfo, grpc.UnaryHandler) (any, error) {
				status := &resourcepb.ConnectionOutput{
					StatusJson: []byte(`{"connection":{"id":"a"},"error":"","details":"",` + c.sent + `}`),
				}
				return &resourcepb.Response{
					Version: contract.ResourceWire, Result: &resourcepb.Response_Connection{Connection: status},
				}, nil
			}
			s := grpc.NewServer(grpc.UnaryInterceptor(answer))
			RegisterServer(s, newKeyedConnections())
			got, err := NewClient(pipe(t, s)).CheckConnection(t.Context(), "a")
			require.NoError(t, err)
			require.Equal(t, c.want, got.WaitsFor)
		})
	}
}

// A start holds its caller, so the state is what says why it takes so long.
func TestARegisteredStateSaysThatItWaitsForALogin(t *testing.T) {
	for name, c := range map[string]struct {
		state types.ConnectionStatusCode
		waits types.ConnectionWait
		want  types.ConnectionWait
	}{
		"a login":            {types.ConnectionStatusPending, types.ConnectionWaitsForLogin, types.ConnectionWaitsForLogin},
		"nothing":            {types.ConnectionStatusPending, "", ""},
		"words in its place": {types.ConnectionStatusPending, loginWords, ""},
		"one that is up":     {types.ConnectionStatusConnected, types.ConnectionWaitsForLogin, ""},
	} {
		t.Run(name, func(t *testing.T) {
			client := NewClient(waiting(t, types.ConnectionStatus{Status: c.state, WaitsFor: c.waits}))
			got, err := client.GetConnectionStatus(t.Context(), "a")
			require.NoError(t, err)
			require.Equal(t, c.state, got.Status)
			require.Equal(t, c.want, got.WaitsFor)
		})
	}
}
