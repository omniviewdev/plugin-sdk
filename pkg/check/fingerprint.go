package check

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// FingerprintVersion tags the encoding of Fingerprint and is the first element of what it hashes. A future encoding
// must use a new tag so that its fingerprints can never collide with these.
const FingerprintVersion = "omniview.finding.v1"

// DurableSubjectKeyVersion tags the encoding of DurableSubjectKey and is the first element of every durable key. A
// future encoding must use a new tag so that its keys can never collide with these, or with the keys of
// resourcev2.AddressKey, whose first element is resourcev2.AddressKeyVersion.
const DurableSubjectKeyVersion = "omniview.finding-subject.v1"

// Fingerprint returns the fingerprint of a finding: the SHA-256, as 64 lowercase hexadecimal characters, of the JSON
// array
//
//	[FingerprintVersion, plugin, check, major, subject, part]
//
// where part is [kind, name], or null for a finding on the whole subject. The array has no HTML escaping and no
// trailing newline, as the key of resourcev2.AddressKey has none.
//
// plugin is the owner of the check, the plugin that ships it or user, check its id, major the major version of the
// check (Check.Major) and subject the key of the object, from DurableSubjectKey or, for a type with no durable
// identity, resourcev2.AddressKey.
//
// The fingerprint holds no connection id and no incarnation. With a durable subject key it is the same on every restart
// and for every connection to one environment. With an AddressKey it is not stable: that key holds the host-issued
// authority, which the host retires and issues per connection.
//
// Fingerprint does not validate its arguments. They are the identity text of validated values, and the encoding writes
// text that is not valid UTF-8 as U+FFFD, so two such texts would not be told apart.
func Fingerprint(plugin, check string, major int, subject string, part *resourcev2.Part) string {
	var partTuple *[2]string
	if part != nil {
		partTuple = &[2]string{part.Kind, part.Name}
	}
	// A tuple of strings, an integer and an array of strings always encodes.
	preimage, _ := canonicalJSON([6]any{FingerprintVersion, plugin, check, major, subject, partTuple})
	sum := sha256.Sum256(preimage)
	return hex.EncodeToString(sum[:])
}

// DurableSubjectKey returns the key of a subject whose type has a durable identity, for use as the subject of
// Fingerprint. It is the JSON array
//
//	[DurableSubjectKeyVersion, plugin, [[scheme, id], ...], address.Key()]
//
// with no HTML escaping and no trailing newline. The pairs are the strong fingerprints of environment ordered by scheme
// and then by id, so the order in which the environment declares them does not matter, and weak fingerprints and the
// exclusive flag are left out. The address key is a string inside the array. Neither the authority nor the
// incarnation is in the key. plugin is the plugin that owns the type of the subject: the host partitions the schemes of
// environment fingerprints by plugin, so a scheme is only unique within one.
//
// environment is the declaration of a catalog type, as resourcev2.ValidateCatalog admits it. When it holds no strong
// fingerprint the type has no durable identity and must not be given one: DurableSubjectKey then returns no key, false
// and no error, and the subject takes resourcev2.AddressKey as its key and its findings are not stable. It returns an
// error only for an address that cannot have a key, the error of DurableAddress.Key.
//
// The function does not change environment or address.
func DurableSubjectKey(
	plugin string,
	environment []resourcev2.EnvironmentIdentity,
	address resourcev2.DurableAddress,
) (string, bool, error) {
	strong := strongPairs(environment)
	if len(strong) == 0 {
		return "", false, nil
	}
	addressKey, err := address.Key()
	if err != nil {
		return "", false, err
	}
	key, err := canonicalJSON([4]any{DurableSubjectKeyVersion, plugin, strong, addressKey})
	if err != nil {
		return "", false, err
	}
	return string(key), true, nil
}

// strongPairs returns [scheme, id] of every strong fingerprint of environment, ordered by scheme and then by id, in a
// new slice. It is nil when there is none.
func strongPairs(environment []resourcev2.EnvironmentIdentity) [][2]string {
	count := 0
	for _, fingerprint := range environment {
		if fingerprint.Strength == resourcev2.EnvironmentStrong {
			count++
		}
	}
	if count == 0 {
		return nil
	}
	pairs := make([][2]string, 0, count)
	for _, fingerprint := range environment {
		if fingerprint.Strength == resourcev2.EnvironmentStrong {
			pairs = append(pairs, [2]string{fingerprint.Scheme, fingerprint.ID})
		}
	}
	slices.SortFunc(pairs, func(a, b [2]string) int {
		return cmp.Or(strings.Compare(a[0], b[0]), strings.Compare(a[1], b[1]))
	})
	return pairs
}

// canonicalJSON encodes value as compact JSON with no HTML escaping and no trailing newline, the encoding of
// resourcev2.AddressKey. The bytes belong to the caller.
func canonicalJSON(value any) ([]byte, error) {
	var data bytes.Buffer
	encoder := json.NewEncoder(&data)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(data.Bytes(), []byte{'\n'}), nil
}
