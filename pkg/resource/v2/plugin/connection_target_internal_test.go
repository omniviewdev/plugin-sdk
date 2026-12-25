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
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// beforeConnectionTargetAnnounces is what the client of SDK v0.71.0 announces: every trait of this SDK but the
// Target of a connection.
const beforeConnectionTargetAnnounces = beforeConditionsWithoutStatusAnnounces +
	",conditionsWithoutStatus"

func targetingProvider() *keyedConnections {
	provider := newKeyedConnections()
	for i := range provider.list {
		provider.list[i].Target = "sha256:of-" + provider.list[i].ID
	}
	return provider
}

// A connection is decoded strictly, so only a host that announced the trait is sent a Target, on every call and stream
// that carries a connection, and it arrives at this SDK's client.
func TestConnectionTargetsReachOnlyHostsThatAnnouncedThem(t *testing.T) {
	for name, c := range map[string]struct {
		announced string
		reads     bool
	}{
		"a host built before the trait": {beforeConnectionTargetAnnounces, false},
		"a host that reads them only":   {"connectionTarget", true},
		"this SDK's client":             {withDuties, true},
	} {
		t.Run(name, func(t *testing.T) {
			provider := targetingProvider()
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
				assert.Equal(t, c.reads, bytes.Contains(data, []byte(`"target"`)), "%s: %s", operation, data)
			}
			require.NotEmpty(t, provider.list[0].Target, "the plugin's own connection keeps it")
		})
	}

	s := grpc.NewServer()
	RegisterServer(s, targetingProvider())
	client := NewClient(pipe(t, s))
	client.Announce(resourcev2.FeatureConnectionTarget)
	loaded, err := client.LoadConnections(t.Context())
	require.NoError(t, err)
	require.NotEmpty(t, loaded)
	assert.Equal(t, "sha256:of-"+loaded[0].ID, loaded[0].Target)
}

// A host never writes a Target, and a plugin built before the member refuses a connection that holds one.
func TestAHostSendsNoConnectionTarget(t *testing.T) {
	connection := targetingProvider().list[0]
	sent := &requestCatcher{}
	_, err := NewClient(sent).UpdateConnection(t.Context(), connection)
	require.Error(t, err)
	assert.NotContains(t, string(sent.request.GetConnectionJson()), "target")
	err = NewClient(sent).ApplyConnectionOverlay(context.Background(), overlayOf(connection))
	require.Error(t, err)
	assert.NotContains(t, string(sent.request.GetConnectionJson()), "sha256:")
}
