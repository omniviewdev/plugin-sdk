package plugin

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/link"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

func signInProvider() *keyedConnections {
	provider := newKeyedConnections()
	for i := range provider.list {
		provider.list[i].SignIn = []link.SignIn{{Kind: link.KindAWSProfile, Value: "prod@0011223344556677"}}
	}
	return provider
}

// A connection is decoded strictly, so a host that did not announce the trait is sent no sign-in, on the lifecycle
// calls and the ancillary ones, whether or not it reads keys; and one that did is sent it.
func TestTheSignInReachesOnlyHostsThatAnnouncedIt(t *testing.T) {
	for name, c := range map[string]struct {
		announced      []string
		keys, signedIn bool
	}{
		"a host built before extension traits": {nil, false, false},
		"a host that reads keys only":          {[]string{"connectionKeys"}, true, false},
		"a host that reads sign-ins only":      {[]string{"connectionSignIn"}, false, true},
		"this SDK's client":                    {[]string{thisSDKAnnounces}, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			provider := signInProvider()
			s := &server{impl: provider}
			ancillary := &ancillaryServer{owner: s}
			read := [][]byte{}
			for _, call := range []struct{ operation, id string }{{"load", ""}, {"get", "a"}, {"start", "a"}} {
				out, err := s.Call(announcing(c.announced...), connectionRequest(call.operation, call.id))
				require.NoError(t, err)
				data := out.GetConnection().GetConnectionJson()
				if call.operation == "start" {
					data = out.GetConnection().GetStatusJson()
				}
				read = append(read, data)
			}
			out, err := ancillary.call(announcing(c.announced...), &resourcepb.AncillaryRequest{
				Version: contract.ResourceWire, Operation: ancillaryListConnections,
			})
			require.NoError(t, err)
			read = append(read, out.GetJson())
			for _, data := range read {
				assert.Equal(t, c.signedIn, bytes.Contains(data, []byte(`"signIn"`)), string(data))
				assert.Equal(t, c.keys, bytes.Contains(data, []byte(`"keys"`)))
			}
			require.NotEmpty(t, provider.list[0].SignIn, "the plugin's own connection keeps its sign-in")
		})
	}
}

// requestCatcher is a connection that keeps the request it is given and answers nothing.
type requestCatcher struct {
	grpc.ClientConnInterface

	request *resourcepb.AncillaryRequest
}

func (c *requestCatcher) Invoke(_ context.Context, _ string, args, _ any, _ ...grpc.CallOption) error {
	c.request, _ = args.(*resourcepb.AncillaryRequest)
	return errors.New("not answered")
}

type signInReceiver struct {
	*keyedConnections

	got []types.Connection
}

func (r *signInReceiver) UpdateConnection(_ context.Context, in types.Connection) (types.Connection, error) {
	r.got = append(r.got, in)
	return in, nil
}

func (r *signInReceiver) ApplyConnectionOverlay(_ context.Context, overlay resourcev2.ConnectionOverlay) error {
	r.got = append(r.got, overlay.Upserts...)
	return nil
}

// A host never writes a sign-in, and a plugin built before the member refuses a connection that holds one. A host
// that lists a connection and sends it back sends none.
func TestAHostSendsNoSignInBack(t *testing.T) {
	connection := signInProvider().list[0]
	data, err := encodeConnectionOverlay(resourcev2.ConnectionOverlay{Upserts: []types.Connection{connection}})
	require.NoError(t, err)
	assert.NotContains(t, string(data), "signIn")
	require.NotEmpty(t, connection.SignIn, "the caller's connection is not edited")

	sent := &requestCatcher{}
	_, err = NewClient(sent).UpdateConnection(t.Context(), connection)
	require.Error(t, err)
	require.NotNil(t, sent.request)
	assert.NotContains(t, string(sent.request.GetConnectionJson()), "signIn")
}

// A provider is given no sign-in, whoever sent one.
func TestAProviderIsGivenNoSignIn(t *testing.T) {
	receiver := &signInReceiver{keyedConnections: signInProvider()}
	ancillary := &ancillaryServer{owner: &server{impl: receiver}}
	body := `{"id":"a","signIn":[{"kind":"aws.profile","value":"prod@0011223344556677"}]}`
	for operation, data := range map[string]string{
		ancillaryUpdateConnection:  body,
		connectionOverlayOperation: `{"upserts":[` + body + `]}`,
	} {
		_, err := ancillary.call(announcing(thisSDKAnnounces), &resourcepb.AncillaryRequest{
			Version: contract.ResourceWire, Operation: operation, ConnectionJson: []byte(data),
		})
		require.NoError(t, err, operation)
	}
	require.Len(t, receiver.got, 2)
	for _, got := range receiver.got {
		assert.Empty(t, got.SignIn)
	}
}
