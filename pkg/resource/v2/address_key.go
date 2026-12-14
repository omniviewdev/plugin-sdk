package resourcev2

import (
	"bytes"
	"encoding/json"
)

// AddressKeyVersion tags the encoding of AddressKey and is the first element of
// every key. A future encoding must use a new tag so its keys can never collide
// with these.
const AddressKeyVersion = "omniview.address.v1"

// AddressKey encodes address as one canonical string for use as a map or store
// key. Strings stay opaque: nothing is split, Unicode-normalized, case-folded or
// path-cleaned, so equal keys are equal identities. The key is a JSON array,
//
//	[AddressKeyVersion, provider, authority, type, [[dimension, value], ...], id]
//
// with the scope pairs ordered by dimension, no HTML escaping and no trailing
// newline. ValidateAddress decides which addresses have a key.
//
// The key includes the host-issued Authority, so it is the key for authorization
// and for identity inside a host window. It changes when the host retires an
// authority (a connection stop, an endpoint change or a restart), and one object
// reached through two authorities has two keys. DurableAddress.Key leaves the
// authority out and is the key that holds across connections. The incarnation of
// a ResourceReference is part of neither key. Equal keys are identity only: they
// never grant access and never permit sharing a body, cache or projection
// between routes.
func AddressKey(address ResourceAddress) (string, error) {
	if err := ValidateAddress(address); err != nil {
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
