package plugin

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

func claimingProvider() *keyedConnections {
	provider := newKeyedConnections()
	for i := range provider.list {
		provider.list[i].FormerIDs = types.FormerIDs{"old-" + provider.list[i].ID}
	}
	return provider
}

// A connection is decoded strictly, so only a host that announced the trait is sent a claim, on every call and stream
// that carries a connection.
func TestFormerIDsReachOnlyHostsThatAnnouncedThem(t *testing.T) {
	for name, c := range map[string]struct {
		announced string
		reads     bool
	}{
		"a host built before the trait": {beforeConnectionFormerIDsAnnounces, false},
		"a host that reads them only":   {"connectionFormerIds", true},
		"this SDK's client":             {thisSDKAnnounces, true},
	} {
		t.Run(name, func(t *testing.T) {
			provider := claimingProvider()
			s := grpc.NewServer()
			RegisterServer(s, provider)
			conn := pipe(t, s)
			host := rawClient{conn: conn, announced: []string{c.announced}}
			client := resourcepb.NewResourceProviderClient(conn)
			read := map[string][]byte{"watch": host.watch(t), "list": host.list(t)}
			for _, call := range []struct{ operation, id string }{
				{"load", ""}, {"get", "a"}, {"start", "a"}, {"check", "a"}, {"state", "a"}, {"stop", "a"},
			} {
				out, err := client.Call(host.context(t), connectionRequest(call.operation, call.id))
				require.NoError(t, err, call.operation)
				data := out.GetConnection().GetConnectionJson()
				if len(data) == 0 {
					data = out.GetConnection().GetStatusJson()
				}
				read[call.operation] = data
			}
			for _, operation := range []string{nativeConnectionsOperation, ancillaryUpdateConnection} {
				var out resourcepb.AncillaryResponse
				require.NoError(t, conn.Invoke(host.context(t), resourcepb.ResourceAncillary_Call_FullMethodName,
					&resourcepb.AncillaryRequest{
						Version: contract.ResourceWire, Operation: operation,
						ConnectionJson: map[string][]byte{ancillaryUpdateConnection: []byte(`{"id":"a"}`)}[operation],
					}, &out))
				read[operation] = out.GetJson()
			}
			for operation, data := range read {
				require.NotEmpty(t, data, operation)
				assert.Equal(t, c.reads, bytes.Contains(data, []byte(`"formerIds"`)), "%s: %s", operation, data)
			}
			require.NotEmpty(t, provider.list[0].FormerIDs, "the plugin's own connection keeps its claim")
		})
	}
}

func overlayOf(connection types.Connection) resourcev2.ConnectionOverlay {
	return resourcev2.ConnectionOverlay{Upserts: []types.Connection{connection}}
}

// A host never writes a claim, and a plugin built before the member refuses a connection that holds one.
func TestAHostSendsNoFormerIDs(t *testing.T) {
	connection := claimingProvider().list[0]
	sent := &requestCatcher{}
	_, err := NewClient(sent).UpdateConnection(t.Context(), connection)
	require.Error(t, err)
	assert.NotContains(t, string(sent.request.GetConnectionJson()), "formerIds")
	err = NewClient(sent).ApplyConnectionOverlay(context.Background(), overlayOf(connection))
	require.Error(t, err)
	assert.NotContains(t, string(sent.request.GetConnectionJson()), "formerIds")
	require.NotEmpty(t, connection.FormerIDs)
}

// A provider is given no claim, whoever sent one.
func TestAProviderIsGivenNoFormerIDs(t *testing.T) {
	receiver := &signInReceiver{keyedConnections: claimingProvider()}
	ancillary := &ancillaryServer{owner: &server{impl: receiver}}
	for operation, data := range map[string]string{
		ancillaryUpdateConnection:  `{"id":"a","formerIds":["x"]}`,
		connectionOverlayOperation: `{"upserts":[{"id":"a","formerIds":["x"]}]}`,
	} {
		_, err := ancillary.call(announcing(thisSDKAnnounces), &resourcepb.AncillaryRequest{
			Version: contract.ResourceWire, Operation: operation, ConnectionJson: []byte(data),
		})
		require.NoError(t, err, operation)
	}
	require.Len(t, receiver.got, 2)
	for _, got := range receiver.got {
		assert.Empty(t, got.FormerIDs)
	}
}
