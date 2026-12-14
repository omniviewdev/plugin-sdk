package resourcev2_test

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// addressKeyGolden holds the exact bytes of the key for a corpus of addresses. The corpus is every input the host's
// tests of its own CanonicalAddressKey covered before the key moved here, plus the addresses whose keys the Graph
// page and the resource query spike mirror. Another repository can read the same file to check its own key.
const addressKeyGolden = "testdata/address_key.json"

type goldenScopeEntry struct {
	Dimension string `json:"dimension"`
	Value     string `json:"value"`
}

type goldenAddress struct {
	Provider  string             `json:"provider"`
	Authority string             `json:"authority"`
	Type      string             `json:"type"`
	Scope     []goldenScopeEntry `json:"scope"`
	ID        string             `json:"id"`
}

type goldenCase struct {
	Name    string        `json:"name"`
	Address goldenAddress `json:"address"`
	Key     string        `json:"key"`
}

type goldenKeys struct {
	Version string       `json:"version"`
	About   string       `json:"about"`
	Valid   []goldenCase `json:"valid"`
	Invalid []goldenCase `json:"invalid"`
}

// address builds the address with its scope in the order the file lists it, which JSON decoding of a
// ResourceAddress would not keep.
func (c goldenCase) address() resourcev2.ResourceAddress {
	scope := make([]resourcev2.ScopeEntry, len(c.Address.Scope))
	for i, entry := range c.Address.Scope {
		scope[i] = resourcev2.ScopeEntry{Dimension: entry.Dimension, Value: entry.Value}
	}
	return resourcev2.ResourceAddress{
		Provider: c.Address.Provider, Authority: c.Address.Authority, Type: c.Address.Type,
		Scope: scope, ID: c.Address.ID,
	}
}

func loadGoldenKeys(t *testing.T) goldenKeys {
	t.Helper()
	data, err := os.ReadFile(addressKeyGolden)
	require.NoError(t, err)
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var golden goldenKeys
	require.NoError(t, decoder.Decode(&golden))
	require.NotEmpty(t, golden.Valid)
	require.NotEmpty(t, golden.Invalid)
	return golden
}

func TestAddressKeyIsTheExactBytesOfTheGoldenFile(t *testing.T) {
	golden := loadGoldenKeys(t)
	require.Equal(t, "omniview.address.v1", resourcev2.AddressKeyVersion)
	require.Equal(t, resourcev2.AddressKeyVersion, golden.Version)

	owners := make(map[string]string, len(golden.Valid))
	for _, tc := range golden.Valid {
		t.Run(tc.Name, func(t *testing.T) {
			key, err := resourcev2.AddressKey(tc.address())
			require.NoError(t, err)
			require.Equal(t, tc.Key, key)

			again, err := resourcev2.AddressKey(tc.address())
			require.NoError(t, err)
			require.Equal(t, key, again)

			// Opaque identities stay distinct: no two addresses of the corpus share a key.
			owner, taken := owners[key]
			require.False(t, taken, "the key is also the key of %q", owner)
			owners[key] = tc.Name
		})
	}
	require.Len(t, owners, len(golden.Valid))
}

// TestAddressKeyDecodesBackToTheAddress reads a key as the host reads one: a tuple of six, led by the version.
func TestAddressKeyDecodesBackToTheAddress(t *testing.T) {
	for _, tc := range loadGoldenKeys(t).Valid {
		t.Run(tc.Name, func(t *testing.T) {
			address := tc.address()
			key, err := resourcev2.AddressKey(address)
			require.NoError(t, err)

			var (
				version, provider, authority, typeID, id string
				pairs                                    [][2]string
			)
			tuple := [6]any{&version, &provider, &authority, &typeID, &pairs, &id}
			require.NoError(t, json.Unmarshal([]byte(key), &tuple))
			require.Equal(t, resourcev2.AddressKeyVersion, version)
			require.Equal(t, address.Provider, provider)
			require.Equal(t, address.Authority, authority)
			require.Equal(t, address.Type, typeID)
			require.Equal(t, address.ID, id)

			want := make([][2]string, len(address.Scope))
			for i, entry := range address.Scope {
				want[i] = [2]string{entry.Dimension, entry.Value}
			}
			slices.SortFunc(want, func(a, b [2]string) int { return strings.Compare(a[0], b[0]) })
			require.Equal(t, want, pairs)
		})
	}
}

// TestAddressKeyIgnoresScopeOrderAndIncarnation checks canonical scope order without changing address identity.
func TestAddressKeyIgnoresScopeOrderAndIncarnation(t *testing.T) {
	for _, tc := range loadGoldenKeys(t).Valid {
		t.Run(tc.Name, func(t *testing.T) {
			address := tc.address()
			key, err := resourcev2.AddressKey(address)
			require.NoError(t, err)

			reversed := address
			reversed.Scope = slices.Clone(address.Scope)
			slices.Reverse(reversed.Scope)
			reversedKey, err := resourcev2.AddressKey(reversed)
			require.NoError(t, err)
			require.Equal(t, key, reversedKey)
			require.Equal(t, tc.address().Scope, address.Scope, "key construction must not mutate the caller's scope")

			if len(address.Scope) == 0 {
				address.Scope = nil
				nilKey, nilErr := resourcev2.AddressKey(address)
				require.NoError(t, nilErr)
				require.Equal(t, key, nilKey, "a nil scope and an empty one are the same identity")
				require.Contains(t, key, ",[],")
			}

			// SDK JSON canonicalizes the scope order without changing address identity, and the incarnation of
			// a reference guards the reference; it is not part of logical address equality.
			for _, incarnation := range []*string{nil, new("first/::|雪"), new("second")} {
				data, marshalErr := json.Marshal(resourcev2.ResourceReference{Address: reversed, Incarnation: incarnation})
				require.NoError(t, marshalErr)
				var roundtrip resourcev2.ResourceReference
				require.NoError(t, json.Unmarshal(data, &roundtrip))
				require.Equal(t, incarnation, roundtrip.Incarnation)
				roundtripKey, keyErr := resourcev2.AddressKey(roundtrip.Address)
				require.NoError(t, keyErr)
				require.Equal(t, key, roundtripKey)
			}
		})
	}
}

// TestAddressKeyOfAnOpaqueTuple is the host's TestAuthorityCanonicalAddressOpaqueTuple, with its expected string.
func TestAddressKeyOfAnOpaqueTuple(t *testing.T) {
	address := resourcev2.ResourceAddress{
		Provider: "p/雪", Authority: "a/b", Type: "group/type", ID: "opaque/id<>&\u2028\u2029\"\\\n",
		Scope: []resourcev2.ScopeEntry{{Dimension: "雪", Value: "x/y"}, {Dimension: "a", Value: "é"}},
	}
	const want = `["omniview.address.v1","p/雪","a/b","group/type",[["a","é"],["雪","x/y"]],` +
		`"opaque/id<>&\u2028\u2029\"\\\n"]`

	key, err := resourcev2.AddressKey(address)
	require.NoError(t, err)
	require.Equal(t, want, key)
	require.Equal(t, "雪", address.Scope[0].Dimension)

	address.Scope[0], address.Scope[1] = address.Scope[1], address.Scope[0]
	reordered, err := resourcev2.AddressKey(address)
	require.NoError(t, err)
	require.Equal(t, key, reordered)

	address.ID = strings.ReplaceAll(address.ID, "/", "//")
	different, err := resourcev2.AddressKey(address)
	require.NoError(t, err)
	require.NotEqual(t, key, different)

	address.Scope = append(address.Scope, address.Scope[0])
	_, err = resourcev2.AddressKey(address)
	require.Error(t, err)

	address.Scope = nil
	empty, err := resourcev2.AddressKey(address)
	require.NoError(t, err)
	require.Contains(t, empty, `,[],`)
}

func TestAddressKeyRefusesAnInvalidAddress(t *testing.T) {
	golden := loadGoldenKeys(t)
	for _, tc := range golden.Invalid {
		t.Run(tc.Name, func(t *testing.T) {
			key, err := resourcev2.AddressKey(tc.address())
			require.Error(t, err)
			require.Equal(t, "INVALID_REQUEST", resourcev2.ErrorCode(err))
			require.Empty(t, key)
		})
	}

	// JSON cannot carry text that is not UTF-8, so the file cannot list these.
	valid := golden.Valid[0].address()
	for _, tc := range []struct {
		name   string
		mutate func(*resourcev2.ResourceAddress)
	}{
		{"provider", func(a *resourcev2.ResourceAddress) { a.Provider = "bad\xff" }},
		{"authority", func(a *resourcev2.ResourceAddress) { a.Authority = "bad\xc3" }},
		{"type", func(a *resourcev2.ResourceAddress) { a.Type = "\xed\xa0\x80" }},
		{"ID", func(a *resourcev2.ResourceAddress) { a.ID = "bad\xf0\x9f" }},
		{"dimension", func(a *resourcev2.ResourceAddress) {
			a.Scope = []resourcev2.ScopeEntry{{Dimension: "bad\xff", Value: "one"}}
		}},
		{"value", func(a *resourcev2.ResourceAddress) {
			a.Scope = []resourcev2.ScopeEntry{{Dimension: "dimension", Value: "bad\xff"}}
		}},
	} {
		t.Run("invalid UTF-8 in the "+tc.name, func(t *testing.T) {
			address := valid
			tc.mutate(&address)
			key, err := resourcev2.AddressKey(address)
			require.Error(t, err)
			require.Equal(t, "INVALID_REQUEST", resourcev2.ErrorCode(err))
			require.Empty(t, key)
		})
	}
}
