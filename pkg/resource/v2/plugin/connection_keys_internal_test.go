package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/link"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// connectionV046 is a connection as SDK v0.46.1 decodes it: a host built on that SDK knows no member beyond these, and
// refuses a connection that has one it does not know.
type connectionV046 struct {
	LastRefresh time.Time                 `json:"last_refresh"`
	Data        map[string]any            `json:"data"`
	Labels      map[string]any            `json:"labels"`
	Lifecycle   types.ConnectionLifecycle `json:"lifecycle"`
	ID          string                    `json:"id"`
	UID         string                    `json:"uid"`
	Name        string                    `json:"name"`
	Description string                    `json:"description"`
	Avatar      string                    `json:"avatar"`
	ExpiryTime  time.Duration             `json:"expiry_time"`
	Client      any                       `json:"Client"`
}

// statusV046 is a connection status as SDK v0.46.1 decodes it.
type statusV046 struct {
	Connection *connectionV046            `json:"connection"`
	Status     types.ConnectionStatusCode `json:"status"`
	Error      string                     `json:"error"`
	Details    string                     `json:"details"`
}

// decodesAsV046 decodes the JSON of a connection result as a host of SDK v0.46.1 does, with no member it does not
// know, and says whether it was refused.
func decodesAsV046(t *testing.T, shape string, data []byte) error {
	t.Helper()
	var target any
	switch shape {
	case "list":
		target = new([]connectionV046)
	case "connection":
		target = new(connectionV046)
	case "status":
		target = new(statusV046)
	default:
		t.Fatalf("unknown shape %q", shape)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target)
}

// keyedConnections is a provider whose connections hold the keys that their configuration states.
type keyedConnections struct {
	countProvider

	list []types.Connection
}

func keyedKeys() []link.ConnectionKey {
	return []link.ConnectionKey{
		{Kind: link.KindHTTPOrigin, Value: "https://AB12CD.gr7.us-east-1.eks.amazonaws.com"},
		{Kind: link.KindX509SPKI, Value: "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"},
	}
}

func newKeyedConnections() *keyedConnections {
	return &keyedConnections{list: []types.Connection{
		{ID: "a", Name: "A", Keys: keyedKeys()},
		{ID: "b", Name: "B", Keys: keyedKeys()},
	}}
}

func (p *keyedConnections) find(id string) (types.Connection, error) {
	for _, c := range p.list {
		if c.ID == id {
			return c, nil
		}
	}
	return types.Connection{}, resourcev2.NewError("NOT_FOUND", "no such connection")
}

func (p *keyedConnections) status(id string, code types.ConnectionStatusCode) (types.ConnectionStatus, error) {
	c, err := p.find(id)
	return types.ConnectionStatus{Connection: &c, Status: code}, err
}

func (p *keyedConnections) LoadConnections(context.Context) ([]types.Connection, error) {
	return p.list, nil
}

func (p *keyedConnections) GetConnection(_ context.Context, id string) (types.Connection, error) {
	return p.find(id)
}

func (p *keyedConnections) StopConnection(_ context.Context, id string) (types.Connection, error) {
	return p.find(id)
}

func (p *keyedConnections) StartConnection(_ context.Context, id string) (types.ConnectionStatus, error) {
	return p.status(id, types.ConnectionStatusConnected)
}

func (p *keyedConnections) CheckConnection(_ context.Context, id string) (types.ConnectionStatus, error) {
	return p.status(id, types.ConnectionStatusConnected)
}

func (p *keyedConnections) GetConnectionStatus(_ context.Context, id string) (types.ConnectionStatus, error) {
	return p.status(id, types.ConnectionStatusDisconnected)
}

func (p *keyedConnections) ListConnections(context.Context) ([]types.Connection, error) {
	return p.list, nil
}

func (p *keyedConnections) UpdateConnection(_ context.Context, in types.Connection) (types.Connection, error) {
	stored, err := p.find(in.ID)
	stored.Name = in.Name
	return stored, err
}

func (p *keyedConnections) DeleteConnection(context.Context, string) error { return nil }

func (p *keyedConnections) WatchConnections(_ context.Context, out chan<- []types.Connection) error {
	out <- p.list
	return nil
}

func (p *keyedConnections) NativeConnections(context.Context) ([]types.Connection, error) {
	return p.list, nil
}

func (p *keyedConnections) ApplyConnectionOverlay(context.Context, resourcev2.ConnectionOverlay) error {
	return nil
}

func connectionRequest(operation, id string) *resourcepb.Request {
	return &resourcepb.Request{
		Version: contract.ResourceWire,
		Operation: &resourcepb.Request_Connection{
			Connection: &resourcepb.ConnectionInput{Operation: operation, Id: id},
		},
	}
}

// connectionHosts are the hosts a plugin may be asked by, and whether each announced that it reads the keys of a
// connection.
func connectionHosts() []struct {
	name      string
	announced []string
	keys      bool
} {
	return []struct {
		name      string
		announced []string
		keys      bool
	}{
		{"a host built before extension traits", nil, false},
		{"a host of SDK v0.46.1, which reads link keys", []string{v046Announces}, false},
		{"a host that announces only connection keys", []string{"connectionKeys"}, true},
		{"this SDK's client", []string{thisSDKAnnounces}, true},
		{"two headers", []string{"derivedFacts", "connectionKeys"}, true},
		{"another case", []string{"CONNECTIONKEYS"}, false},
	}
}

// What a host that reads keys is sent, and what a host that predates them is sent: the same connections, without the
// member that its strict decoder refuses. Without the trait it would lose every connection of the plugin.
func TestConnectionKeysReachOnlyHostsThatAnnouncedThem(t *testing.T) {
	provider := newKeyedConnections()
	s := &server{impl: provider}
	calls := []struct{ operation, id, shape string }{
		{"load", "", "list"},
		{"get", "a", "connection"},
		{"stop", "b", "connection"},
		{"start", "a", "status"},
		{"check", "b", "status"},
		{"state", "a", "status"},
	}
	for _, host := range connectionHosts() {
		t.Run(host.name, func(t *testing.T) {
			for _, call := range calls {
				out, err := s.Call(announcing(host.announced...), connectionRequest(call.operation, call.id))
				require.NoError(t, err, call.operation)
				data := out.GetConnection().GetConnectionJson()
				if call.shape == "status" {
					data = out.GetConnection().GetStatusJson()
				}
				require.NotEmpty(t, data, call.operation)

				refused := decodesAsV046(t, call.shape, data)
				if host.keys {
					require.Error(t, refused, "%s: the keys are on the wire, and an older host refuses them", call.operation)
				} else {
					require.NoError(t, refused, "%s: an older host reads what it is sent", call.operation)
				}
				assert.Equal(t, host.keys, bytes.Contains(data, []byte(`"keys"`)), call.operation)
			}
		})
	}
	for _, c := range provider.list {
		assert.Equal(t, keyedKeys(), c.Keys, "the plugin's own connection %s keeps its keys", c.ID)
	}
}

// The calls of the ancillary service that carry a connection follow the same rule.
func TestConnectionKeysOfTheAncillaryServiceReachOnlyHostsThatAnnouncedThem(t *testing.T) {
	provider := newKeyedConnections()
	ancillary := &ancillaryServer{owner: &server{impl: provider}}
	update := []byte(`{"id":"a","name":"Renamed"}`)
	calls := []struct{ operation, shape string }{
		{nativeConnectionsOperation, "list"},
		{ancillaryListConnections, "list"},
		{ancillaryUpdateConnection, "connection"},
	}
	for _, host := range connectionHosts() {
		t.Run(host.name, func(t *testing.T) {
			for _, call := range calls {
				out, callErr := ancillary.call(announcing(host.announced...), &resourcepb.AncillaryRequest{
					Version: contract.ResourceWire, Operation: call.operation, ConnectionJson: update,
				})
				require.NoError(t, callErr, call.operation)
				data := out.GetJson()
				require.NotEmpty(t, data, call.operation)

				refused := decodesAsV046(t, call.shape, data)
				if host.keys {
					require.Error(t, refused, "%s: the keys are on the wire, and an older host refuses them", call.operation)
				} else {
					require.NoError(t, refused, "%s: an older host reads what it is sent", call.operation)
				}
			}
		})
	}
	for _, c := range provider.list {
		assert.Equal(t, keyedKeys(), c.Keys, "the plugin's own connection %s keeps its keys", c.ID)
	}
}

// rawClient is a host as the wire sees it: the headers it sends are exactly the ones it is given, and the replies are
// the plugin's, undecoded.
type rawClient struct {
	conn      grpc.ClientConnInterface
	announced []string
}

func (r rawClient) context(t *testing.T) context.Context {
	t.Helper()
	ctx := t.Context()
	for _, value := range r.announced {
		ctx = metadata.AppendToOutgoingContext(ctx, featureExtensionsMetadata, value)
	}
	return ctx
}

func (r rawClient) list(t *testing.T) []byte {
	t.Helper()
	var out resourcepb.AncillaryResponse
	err := r.conn.Invoke(
		r.context(t),
		resourcepb.ResourceAncillary_Call_FullMethodName,
		&resourcepb.AncillaryRequest{Version: contract.ResourceWire, Operation: ancillaryListConnections},
		&out,
	)
	require.NoError(t, err)
	return out.GetJson()
}

func (r rawClient) watchStream(t *testing.T) grpc.ClientStream {
	t.Helper()
	stream, err := r.conn.NewStream(
		r.context(t),
		&resourcepb.ResourceAncillary_ServiceDesc.Streams[0],
		resourcepb.ResourceAncillary_WatchConnections_FullMethodName,
	)
	require.NoError(t, err)
	require.NoError(t, stream.SendMsg(
		&resourcepb.AncillaryRequest{Version: contract.ResourceWire, Operation: "watchConnections"},
	))
	require.NoError(t, stream.CloseSend())
	return stream
}

func (r rawClient) watch(t *testing.T) []byte {
	t.Helper()
	var event resourcepb.ConnectionStreamEvent
	require.NoError(t, r.watchStream(t).RecvMsg(&event))
	return event.GetConnectionsJson()
}

// The header is what decides, on the wire as well as in a unit: a host that sends none is sent no keys, in a list and
// in a watch, and one that sends the SDK client's is sent them.
func TestConnectionKeysFollowTheHeaderOfARealCall(t *testing.T) {
	s := grpc.NewServer()
	RegisterServer(s, newKeyedConnections())
	conn := pipe(t, s)

	older := rawClient{conn: conn, announced: []string{v046Announces}}
	for name, data := range map[string][]byte{"a list": older.list(t), "a watch": older.watch(t)} {
		require.NoError(t, decodesAsV046(t, "list", data), name)
		assert.NotContains(t, string(data), `"keys"`, name)
	}

	current := rawClient{conn: conn, announced: []string{thisSDKAnnounces}}
	for name, data := range map[string][]byte{"a list": current.list(t), "a watch": current.watch(t)} {
		require.Error(t, decodesAsV046(t, "list", data), name)
		var got []types.Connection
		require.NoError(t, decodeConnection(data, &got), name)
		require.Len(t, got, 2, name)
		assert.Equal(t, keyedKeys(), got[0].Keys, name)
	}
}

// The SDK's own client announces the trait, so a plugin and a host that are both built on this SDK keep the keys
// through every call that carries a connection.
func TestTheSDKClientReadsTheKeysOfEveryCallThatCarriesAConnection(t *testing.T) {
	s := grpc.NewServer()
	RegisterServer(s, newKeyedConnections())
	c := NewClient(pipe(t, s))
	ctx := t.Context()
	want := keyedKeys()

	loaded, err := c.LoadConnections(ctx)
	require.NoError(t, err)
	require.Len(t, loaded, 2)
	assert.Equal(t, want, loaded[1].Keys, "load")

	got, err := c.GetConnection(ctx, "a")
	require.NoError(t, err)
	assert.Equal(t, want, got.Keys, "get")

	stopped, err := c.StopConnection(ctx, "a")
	require.NoError(t, err)
	assert.Equal(t, want, stopped.Keys, "stop")

	for name, call := range map[string]func(context.Context, string) (types.ConnectionStatus, error){
		"start": c.StartConnection, "check": c.CheckConnection, "state": c.GetConnectionStatus,
	} {
		status, callErr := call(ctx, "a")
		require.NoError(t, callErr, name)
		require.NotNil(t, status.Connection, name)
		assert.Equal(t, want, status.Connection.Keys, name)
	}

	listed, err := c.ListConnections(ctx)
	require.NoError(t, err)
	assert.Equal(t, want, listed[0].Keys, "list")

	native, err := c.NativeConnections(ctx)
	require.NoError(t, err)
	assert.Equal(t, want, native[0].Keys, "native")

	updated, err := c.UpdateConnection(ctx, types.Connection{ID: "a", Name: "Renamed"})
	require.NoError(t, err)
	assert.Equal(t, want, updated.Keys, "update")
	assert.Equal(t, "Renamed", updated.Name)

	watched := make(chan []types.Connection, 1)
	require.NoError(t, c.WatchConnections(ctx, watched))
	assert.Equal(t, want, (<-watched)[0].Keys, "watch")
}

// A plugin checks its own keys whoever asked, and a host checks what it is sent: a key that a connection may not hold
// is refused, and named, at each end.
func TestAConnectionKeyThatIsRefusedIsNamedAtBothEnds(t *testing.T) {
	bad := []link.ConnectionKey{keyedKeys()[0], {Kind: "acme.serial", Value: "1"}}
	const want = `key 1 of the connection: the kind "acme.serial" is not a core kind`

	provider := newKeyedConnections()
	provider.list[1].Keys = bad
	s := grpc.NewServer()
	RegisterServer(s, provider)
	_, err := NewClient(pipe(t, s)).LoadConnections(t.Context())
	var refused *resourcev2.ResourceOperationError
	require.ErrorAs(t, err, &refused, "a plugin does not send a key it would be refused")
	assert.Equal(t, "INVALID_REQUEST", refused.Code)
	assert.Contains(t, refused.Message, want)
	for _, announced := range [][]string{nil, {thisSDKAnnounces}} {
		_, callErr := (&server{impl: provider}).Call(announcing(announced...), connectionRequest("load", ""))
		require.Error(t, callErr, "a plugin checks its keys whether or not the host reads them: %v", announced)
	}

	data, err := json.Marshal(map[string]any{"id": "requested", "keys": bad})
	require.NoError(t, err)
	hostile := grpc.NewServer()
	resourcepb.RegisterResourceProviderServer(hostile, &maliciousConnectionServer{json: data})
	_, err = NewClient(pipe(t, hostile)).GetConnection(t.Context(), "requested")
	require.ErrorAs(t, err, &refused, "a host does not take a key it would be refused")
	assert.Equal(t, "INVALID_REQUEST", refused.Code)
	assert.Contains(t, refused.Message, want)

	overlay := connectionOverlayWire{
		Upserts: []connectionOverlayUpsert{{Connection: types.Connection{ID: "a", Keys: bad}}},
	}
	require.Error(t, resourcev2.ValidateMetadata(overlay), "an overlay is checked as it crosses the wire")
	overlay.Upserts[0].Keys = keyedKeys()
	require.NoError(t, resourcev2.ValidateMetadata(overlay))
}

func TestInvalidConnectionKeysFailBeforeAncillaryProjection(t *testing.T) {
	provider := newKeyedConnections()
	provider.list[0].Keys[1].Value = "not a digest"
	ancillary := &ancillaryServer{owner: &server{impl: provider}}
	s := grpc.NewServer()
	RegisterServer(s, provider)
	conn := pipe(t, s)

	for _, announced := range [][]string{nil, {thisSDKAnnounces}} {
		for _, op := range []string{nativeConnectionsOperation, ancillaryListConnections, ancillaryUpdateConnection} {
			_, err := ancillary.call(announcing(announced...), &resourcepb.AncillaryRequest{
				Version: contract.ResourceWire, Operation: op, ConnectionJson: []byte(`{"id":"a"}`),
			})
			var refused *resourcev2.ResourceOperationError
			require.ErrorAs(t, err, &refused, "%s for %v", op, announced)
			assert.Equal(t, "INVALID_REQUEST", refused.Code)
			assert.Contains(t, refused.Message, "key 1 of the connection")
		}

		client := rawClient{conn: conn, announced: announced}
		var event resourcepb.ConnectionStreamEvent
		err := client.watchStream(t).RecvMsg(&event)
		require.Error(t, err, "watch for %v", announced)
		assert.Equal(t, "INVALID_REQUEST", resourcev2.ErrorCode(domainError(err)))
	}
}

// A provider's own list of traits never states connectionKeys to a host that did not announce it: a host refuses a
// trait it does not know, and does not start the plugin.
func TestConnectionKeysAreNotStatedToAHostThatDidNotAnnounceThem(t *testing.T) {
	traits := resourcev2.FeatureSet{Traits: []resourcev2.Feature{
		resourcev2.FeatureConnections, resourcev2.FeatureConnectionKeys,
	}}
	assert.Equal(t,
		[]resourcev2.Feature{resourcev2.FeatureConnections},
		withAnnouncedExtensions(announcing(), traits).Traits,
	)
	assert.Equal(t, traits.Traits, withAnnouncedExtensions(announcing("connectionKeys"), traits).Traits)
}
