package plugin

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/link"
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
