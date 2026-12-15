package resourcev2

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The oracle: the key and the validation as they were before the key was built in one append. They stay in this file
// so the tests can compare the two over every input, and are not used anywhere else.

func oracleValidateAddress(a ResourceAddress, declared ...[]Dimension) error {
	if len(declared) > 1 {
		return invalid("multiple identity dimension declarations")
	}
	if err := admission(a); err != nil {
		return err
	}
	for _, s := range []string{a.Provider, a.Authority, a.Type, a.ID} {
		if err := text(s, true); err != nil {
			return err
		}
	}
	var allowed map[string]bool
	if len(declared) > 0 {
		var err error
		allowed, err = dimensions(declared[0])
		if err != nil {
			return err
		}
	}
	seen := make(map[string]bool, len(a.Scope))
	for _, s := range a.Scope {
		if err := text(s.Dimension, true); err != nil {
			return err
		}
		if seen[s.Dimension] {
			return invalid("duplicate identity dimension")
		}
		seen[s.Dimension] = true
		if err := validateIdentityDimension(s.Dimension, s.Value, allowed); err != nil {
			return err
		}
	}
	if allowed != nil && len(seen) != len(allowed) {
		return invalid("missing identity dimension")
	}
	return nil
}

func oracleValidateDurableAddress(a DurableAddress) error {
	if err := admission(a); err != nil {
		return err
	}
	for _, s := range []string{a.Provider, a.Type, a.ID} {
		if err := text(s, true); err != nil {
			return err
		}
	}
	seen := make(map[string]bool, len(a.Scope))
	for _, entry := range a.Scope {
		if err := validateEntry(entry); err != nil {
			return err
		}
		if seen[entry.Dimension] {
			return invalid("duplicate identity dimension")
		}
		seen[entry.Dimension] = true
	}
	return nil
}

func oracleAddressKey(address ResourceAddress) (string, error) {
	if err := oracleValidateAddress(address); err != nil {
		return "", err
	}
	scope := sortedScope(address.Scope)
	pairs := make([][2]string, len(scope))
	for i, entry := range scope {
		pairs[i] = [2]string{entry.Dimension, entry.Value}
	}
	tuple := [6]any{AddressKeyVersion, address.Provider, address.Authority, address.Type, pairs, address.ID}
	var data bytes.Buffer
	encoder := json.NewEncoder(&data)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(tuple); err != nil {
		return "", err
	}
	return string(bytes.TrimSuffix(data.Bytes(), []byte{'\n'})), nil
}

func oracleDurableKey(a DurableAddress) (string, error) {
	if err := oracleValidateDurableAddress(a); err != nil {
		return "", err
	}
	scope := sortedScope(a.Scope)
	pairs := make([][2]string, len(scope))
	for i, entry := range scope {
		pairs[i] = [2]string{entry.Dimension, entry.Value}
	}
	tuple := [5]any{durableAddressKeyVersion, a.Provider, a.Type, pairs, a.ID}
	var data bytes.Buffer
	encoder := json.NewEncoder(&data)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(tuple); err != nil {
		return "", err
	}
	return string(bytes.TrimSuffix(data.Bytes(), []byte{'\n'})), nil
}

// sameOutcome compares what two calls returned: the key, and for a refusal the code and the words.
func sameOutcome(key string, err error, wantKey string, wantErr error) string {
	switch {
	case (err == nil) != (wantErr == nil):
		return fmt.Sprintf("error %v, oracle error %v", err, wantErr)
	case err != nil && (err.Error() != wantErr.Error() || ErrorCode(err) != ErrorCode(wantErr)):
		return fmt.Sprintf("error %q (%s), oracle error %q (%s)", err, ErrorCode(err), wantErr, ErrorCode(wantErr))
	case key != wantKey:
		return fmt.Sprintf("key %q, oracle key %q", key, wantKey)
	}
	return ""
}

// differences compares every key of address, the address key, its append form and the durable key, with the
// oracle's, and returns what differs. It also checks that the caller's scope is left as it was.
func differences(address ResourceAddress) []string {
	var found []string
	scope := slices.Clone(address.Scope)

	wantKey, wantErr := oracleAddressKey(address)
	key, err := AddressKey(address)
	if diff := sameOutcome(key, err, wantKey, wantErr); diff != "" {
		found = append(found, "AddressKey: "+diff)
	}

	// Once to a dst with no room and once to a dst with exactly the room the key needs.
	const prefix = "prefix:"
	full := append(make([]byte, 0, len(prefix)), prefix...)
	room := append(make([]byte, 0, len(prefix)+len(wantKey)), prefix...)
	for name, dst := range map[string][]byte{"no room": full, "room": room} {
		appended, appendErr := AppendAddressKey(dst, address)
		got := ""
		switch {
		case appendErr != nil && string(appended) != prefix:
			found = append(found, "AppendAddressKey ("+name+"): a refusal changed dst")
		case appendErr == nil && !strings.HasPrefix(string(appended), prefix):
			found = append(found, "AppendAddressKey ("+name+"): dst lost its prefix")
		case appendErr == nil:
			got = strings.TrimPrefix(string(appended), prefix)
		}
		if diff := sameOutcome(got, appendErr, wantKey, wantErr); diff != "" {
			found = append(found, "AppendAddressKey ("+name+"): "+diff)
		}
	}

	durable := DurableAddress{Provider: address.Provider, Type: address.Type, Scope: address.Scope, ID: address.ID}
	wantKey, wantErr = oracleDurableKey(durable)
	key, err = durable.Key()
	if diff := sameOutcome(key, err, wantKey, wantErr); diff != "" {
		found = append(found, "DurableAddress.Key: "+diff)
	}

	if !slices.Equal(scope, address.Scope) {
		found = append(found, "the caller's scope changed")
	}
	return found
}

func requireNoDifferences(t *testing.T, address ResourceAddress) {
	t.Helper()
	require.Empty(t, differences(address), "address %#v", address)
}

type oracleGolden struct {
	Valid   []oracleGoldenCase `json:"valid"`
	Invalid []oracleGoldenCase `json:"invalid"`
}

type oracleGoldenCase struct {
	Name    string `json:"name"`
	Address struct {
		Provider  string `json:"provider"`
		Authority string `json:"authority"`
		Type      string `json:"type"`
		Scope     []struct {
			Dimension string `json:"dimension"`
			Value     string `json:"value"`
		} `json:"scope"`
		ID string `json:"id"`
	} `json:"address"`
	Key string `json:"key"`
}

func TestAddressKeyOracleOverTheGoldenFile(t *testing.T) {
	data, err := os.ReadFile("testdata/address_key.json")
	require.NoError(t, err)
	var golden oracleGolden
	require.NoError(t, json.Unmarshal(data, &golden))
	require.NotEmpty(t, golden.Valid)
	require.NotEmpty(t, golden.Invalid)
	for i, tc := range slices.Concat(golden.Valid, golden.Invalid) {
		a := tc.Address
		address := ResourceAddress{Provider: a.Provider, Authority: a.Authority, Type: a.Type, ID: a.ID}
		for _, entry := range a.Scope {
			address.Scope = append(address.Scope, ScopeEntry{Dimension: entry.Dimension, Value: entry.Value})
		}
		requireNoDifferences(t, address)
		if i < len(golden.Valid) {
			key, keyErr := AddressKey(address)
			require.NoError(t, keyErr, tc.Name)
			require.Equal(t, tc.Key, key, tc.Name)
		}
	}
}

// escapeSamples are strings that JSON writes in its own way or that the key must leave alone.
//
//nolint:gochecknoglobals // a read-only corpus the tests share
var escapeSamples = []string{
	"", "plain", "a/b", "雪", "é", "😀", "a\u00a0b", "\u0080", "\u07ff", "\u0800", "\uffff", "\U0010ffff",
	"\u2027", "\u2028", "\u2029", "\u202a", "x\u2028y\u2029z", "\u2028\u2029", "\u2028\u2028", "\u2029\u2029x",
	"\u00e2\u0080\u00a8", "\ufffd", "a\ufffdb", "\ufeff", "\u200b", "\u0085",
	`"`, `\`, `\"`, `"\`, `<>&`, "<script>&amp;</script>", "'", "\x7f", "a\x7fb",
	"\x00", "\x01", "\x08", "\x09", "\x0a", "\x0b", "\x0c", "\x0d", "\x1f", "\x00\x1f", "tab\there\nnew\rline",
	"\x1b[31mred\x1b[0m", `{"a":[1,2]}`, `["omniview.address.v1","x"]`, ",", "[]", "[[\"a\",\"b\"]]",
	strings.Repeat("long/segment-", 64), strings.Repeat("\u2028", 40), strings.Repeat("\x00", 40),
}

// invalidSamples are strings that are not UTF-8: the key refuses them, and refuses them with the same words.
//
//nolint:gochecknoglobals // a read-only corpus the tests share
var invalidSamples = []string{
	"\xff", "bad\xc3", "\xed\xa0\x80", "\xf0\x9f", "\xe2\x80", "\xe2\x80\xa8\xe2", "\xc0\xaf", "a\x80b",
	"\xf4\x90\x80\x80",
}

func TestAddressKeyOracleEveryByteInEveryPlace(t *testing.T) {
	base := ResourceAddress{
		Provider: "p", Authority: "a", Type: "t", ID: "i",
		Scope: []ScopeEntry{{Dimension: "d1", Value: "v1"}, {Dimension: "d0", Value: "v0"}},
	}
	set := []func(*ResourceAddress, string){
		func(a *ResourceAddress, s string) { a.Provider = s },
		func(a *ResourceAddress, s string) { a.Authority = s },
		func(a *ResourceAddress, s string) { a.Type = s },
		func(a *ResourceAddress, s string) { a.ID = s },
		func(a *ResourceAddress, s string) { a.Scope[0].Dimension = s },
		func(a *ResourceAddress, s string) { a.Scope[0].Value = s },
		func(a *ResourceAddress, s string) { a.Scope[1].Value = s },
	}
	samples := slices.Clone(escapeSamples)
	for b := range 0x100 {
		samples = append(samples, string([]byte{byte(b)}), "<"+string([]byte{byte(b)})+">")
	}
	for r := rune(0); r < 0x3000; r++ {
		samples = append(samples, "a"+string(r)+"b")
	}
	samples = append(samples, invalidSamples...)
	for _, place := range set {
		for _, sample := range samples {
			address := base
			address.Scope = slices.Clone(base.Scope)
			place(&address, sample)
			if diff := differences(address); len(diff) != 0 {
				require.Empty(t, diff, "sample %q", sample)
			}
		}
	}
}

// TestJSONTextIsWhatEncodingJSONWrites holds the one string writer, which the key and the tagged value share, to
// encoding/json with HTML escaping on and off, over every valid string of the samples, every byte and every rune
// below U+3000.
func TestJSONTextIsWhatEncodingJSONWrites(t *testing.T) {
	samples := slices.Clone(escapeSamples)
	for b := range 0x80 {
		samples = append(samples, string([]byte{byte(b)}), "<"+string([]byte{byte(b)})+">")
	}
	for r := rune(0); r < 0x3000; r++ {
		samples = append(samples, "a"+string(r)+"b")
	}
	for _, escapeHTML := range []bool{false, true} {
		for _, sample := range samples {
			var data bytes.Buffer
			encoder := json.NewEncoder(&data)
			encoder.SetEscapeHTML(escapeHTML)
			require.NoError(t, encoder.Encode(sample))
			want := bytes.TrimSuffix(data.Bytes(), []byte{'\n'})
			if got := appendJSONText([]byte("x"), sample, escapeHTML); string(got) != "x"+string(want) {
				require.Equal(t, "x"+string(want), string(got), "escapeHTML %v, sample %q", escapeHTML, sample)
			}
		}
	}
}

func TestAddressKeyOracleOverScopeShapes(t *testing.T) {
	dimensionPool := []string{"zone", "a", "namespace", "雪", "ab", "b", "Zone", "", "z\u2028", "a\x00", "a b", "ä"}
	rng := rand.New(rand.NewPCG(7, 11))
	for n := 0; n <= 12; n++ {
		for range 200 {
			scope := make([]ScopeEntry, n)
			// Distinct dimensions, in any order: the first n of a shuffle.
			pool := slices.Clone(dimensionPool)
			rng.Shuffle(len(pool), func(i, j int) { pool[i], pool[j] = pool[j], pool[i] })
			for i := range scope {
				scope[i] = ScopeEntry{Dimension: pool[i%len(pool)], Value: escapeSamples[rng.IntN(len(escapeSamples))]}
			}
			address := ResourceAddress{Provider: "p", Authority: "a", Type: "t", ID: "id", Scope: scope}
			requireNoDifferences(t, address)

			// The same scope reversed, and with a repeated dimension: the first repeat in order is the refusal.
			reversed := address
			reversed.Scope = slices.Clone(scope)
			slices.Reverse(reversed.Scope)
			requireNoDifferences(t, reversed)
			if n > 1 {
				repeated := address
				repeated.Scope = slices.Clone(scope)
				repeated.Scope[rng.IntN(n)].Dimension = repeated.Scope[rng.IntN(n)].Dimension
				requireNoDifferences(t, repeated)
				repeated.Scope[n-1].Dimension = repeated.Scope[0].Dimension
				requireNoDifferences(t, repeated)
			}
		}
	}

	// A nil scope and an empty one.
	requireNoDifferences(t, ResourceAddress{Provider: "p", Authority: "a", Type: "t", ID: "id"})
	requireNoDifferences(t, ResourceAddress{Provider: "p", Authority: "a", Type: "t", ID: "id", Scope: []ScopeEntry{}})
}

// TestAddressKeyOracleOverTheLimits checks the two ceilings admission has for an identity, which the key meets
// without reflection: the bytes of every string together and the entries of a scope.
func TestAddressKeyOracleOverTheLimits(t *testing.T) {
	half := strings.Repeat("x", MaxMessageBytes/2+1)
	requireNoDifferences(t, ResourceAddress{Provider: half, Authority: half, Type: "t", ID: "i"})
	requireNoDifferences(t, ResourceAddress{
		Provider: "p", Authority: "a", Type: "t", ID: half, Scope: []ScopeEntry{{Dimension: half, Value: "v"}},
	})
	requireNoDifferences(t, ResourceAddress{Provider: "p\xff", Authority: half, Type: "t", ID: half})
	requireNoDifferences(t, ResourceAddress{Provider: half, Authority: "a\xff", Type: "t", ID: half})
	// The byte ceiling falls before a later string that is not UTF-8.
	requireNoDifferences(t, ResourceAddress{Provider: half, Authority: half, Type: "\xff", ID: "i"})
	// At the ceiling and one byte over it.
	exact := strings.Repeat("y", MaxMessageBytes-3)
	requireNoDifferences(t, ResourceAddress{Provider: exact, Authority: "a", Type: "t", ID: "i"})
	requireNoDifferences(t, ResourceAddress{Provider: exact + "y", Authority: "a", Type: "t", ID: "i"})

	at := make([]ScopeEntry, maxDomainFields)
	for i := range at {
		at[i].Dimension = "d"
	}
	requireNoDifferences(t, ResourceAddress{Provider: "p", Authority: "a", Type: "t", ID: "i", Scope: at})
	over := slices.Concat(at, []ScopeEntry{{Dimension: "d"}})
	requireNoDifferences(t, ResourceAddress{Provider: "p", Authority: "a", Type: "t", ID: "i", Scope: over})
	requireNoDifferences(t, ResourceAddress{Provider: "p\xff", Authority: "a", Type: "t", ID: "i", Scope: over})
}

// randomString is a string of up to five pieces of the samples, mostly valid and seldom not UTF-8.
func randomString(rng *rand.Rand) string {
	var b strings.Builder
	for range rng.IntN(6) {
		if rng.IntN(40) == 0 {
			b.WriteString(invalidSamples[rng.IntN(len(invalidSamples))])
			continue
		}
		b.WriteString(escapeSamples[rng.IntN(len(escapeSamples))])
	}
	if rng.IntN(3) != 0 && b.Len() == 0 {
		b.WriteString("x")
	}
	return b.String()
}

func TestAddressKeyOracleOverRandomAddresses(t *testing.T) {
	const addresses = 150_000
	rng := rand.New(rand.NewPCG(20261215, 4))
	dimensionPool := make([]string, 10)
	for i := range dimensionPool {
		dimensionPool[i] = randomString(rng)
	}
	var valid, refused int
	for range addresses {
		address := ResourceAddress{
			Provider: randomString(rng), Authority: randomString(rng), Type: randomString(rng), ID: randomString(rng),
		}
		address.Scope = make([]ScopeEntry, rng.IntN(11))
		for i := range address.Scope {
			dimension := dimensionPool[rng.IntN(len(dimensionPool))]
			if rng.IntN(4) == 0 {
				dimension = randomString(rng)
			}
			address.Scope[i] = ScopeEntry{Dimension: dimension, Value: randomString(rng)}
		}
		if diff := differences(address); len(diff) != 0 {
			require.Empty(t, diff, "address %#v", address)
		}
		if _, err := AddressKey(address); err != nil {
			refused++
		} else {
			valid++
		}
	}
	// The corpus holds both kinds in numbers that matter.
	require.Greater(t, valid, addresses/10)
	require.Greater(t, refused, addresses/10)
}

func FuzzAddressKey(f *testing.F) {
	seed := func(provider, authority, typeID, id string, scope ...string) {
		f.Add(provider, authority, typeID, id, scope[0], scope[1], scope[2], scope[3], uint8(len(scope)/2))
	}
	seed("p", "a", "t", "i", "", "", "", "")
	seed("p/雪", "a/b", "group/type", "opaque/id<>&\u2028\u2029\"\\\n", "雪", "x/y", "a", "é")
	seed("p", "a", "t", "i", "d", "v", "d", "w")
	seed("p", "a", "t", "i", "z", "1", "a", "2")
	seed("p\xff", "a", "t", "i", "d", "v", "e", "w")
	seed("p", "a", "t", "", "d", "v", "e", "w")
	seed("p", "a", "t", "i", "", "v", "e", "w")
	for _, sample := range escapeSamples {
		seed(sample, sample, sample, sample, sample, sample, sample+"x", sample)
	}
	for _, sample := range invalidSamples {
		seed("p", sample, "t", "i", "d", sample, "e", "w")
	}
	f.Fuzz(func(t *testing.T, provider, authority, typeID, id, d0, v0, d1, v1 string, n uint8) {
		entries := []ScopeEntry{{Dimension: d0, Value: v0}, {Dimension: d1, Value: v1}}
		address := ResourceAddress{
			Provider: provider, Authority: authority, Type: typeID, ID: id,
			Scope: entries[:int(n)%3],
		}
		if diff := differences(address); len(diff) != 0 {
			t.Fatalf("%v", diff)
		}
	})
}
