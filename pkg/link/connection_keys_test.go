package link_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/link"
)

// accounts returns n keys of different accounts.
func accounts(n int) []link.ConnectionKey {
	out := make([]link.ConnectionKey, n)
	for i := range out {
		out[i] = link.ConnectionKey{Kind: link.KindAWSAccount, Value: "1234567890" + strconv.Itoa(10+i)}
	}
	return out
}

func TestAConnectionHoldsKeysOfTheCoreKindsThatItsConfigurationStates(t *testing.T) {
	require.NoError(t, link.ValidateConnectionKeys(nil))
	require.NoError(t, link.ValidateConnectionKeys([]link.ConnectionKey{}))
	require.NoError(t, link.ValidateConnectionKeys([]link.ConnectionKey{
		{Kind: link.KindHTTPOrigin, Value: "HTTPS://ABCDEF0123456789.GR7.us-east-1.eks.amazonaws.com:443/"},
		{Kind: link.KindX509SPKI, Value: digestHex},
		{Kind: link.KindAWSAccount, Value: "123456789012"},
	}))
	require.NoError(t, link.ValidateConnectionKeys(accounts(link.MaxConnectionKeys)), "a connection holds sixteen")
}

func TestAConnectionKeyThatIsWrongIsRefusedAndNamed(t *testing.T) {
	const secret = "hunter2"
	good := link.ConnectionKey{Kind: link.KindAWSAccount, Value: "123456789012"}
	origin := func(value string) link.ConnectionKey {
		return link.ConnectionKey{Kind: link.KindHTTPOrigin, Value: value}
	}
	for name, tc := range map[string]struct {
		keys []link.ConnectionKey
		want string
	}{
		"a kind a plugin adds": {
			keys: []link.ConnectionKey{good, {Kind: "acme.serial", Value: "1"}},
			want: `key 1 of the connection: the kind "acme.serial" is not a core kind`,
		},
		"a kind of any length": {
			keys: []link.ConnectionKey{{Kind: strings.Repeat("k", 10_000), Value: "1"}},
			want: "key 0 of the connection: the kind is not a core kind",
		},
		"a value its kind refuses": {
			keys: []link.ConnectionKey{good, {Kind: link.KindAWSAccount, Value: "99999"}},
			want: `key 1 of the connection: the value is not one that the kind "aws.account" accepts`,
		},
		"an origin with a user": {
			keys: []link.ConnectionKey{origin("https://admin:" + secret + "@cluster.example")},
			want: `key 0 of the connection: the value is not one that the kind "http.origin" accepts`,
		},
		"the same key twice": {
			keys: []link.ConnectionKey{good, good},
			want: "key 1 of the connection repeats an earlier key",
		},
		"one key in two spellings": {
			keys: []link.ConnectionKey{origin("https://Cluster.example:443"), origin("https://cluster.example/path")},
			want: "key 1 of the connection repeats an earlier key",
		},
		"one more than a connection holds": {
			keys: accounts(link.MaxConnectionKeys + 1),
			want: "key 16 is over",
		},
	} {
		err := link.ValidateConnectionKeys(tc.keys)
		require.ErrorIs(t, err, link.ErrInvalid, name)
		assert.Contains(t, err.Error(), tc.want, name)
		assert.NotContains(t, err.Error(), secret, "%s: a value is never in an error", name)
		assert.NotContains(t, err.Error(), "99999", "%s: a value is never in an error", name)
	}
}
