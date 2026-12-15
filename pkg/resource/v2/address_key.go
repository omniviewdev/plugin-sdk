package resourcev2

import "slices"

// AddressKeyVersion tags the encoding of AddressKey and is the first element of
// every key. A future encoding must use a new tag so its keys can never collide
// with these.
const AddressKeyVersion = "omniview.address.v1"

// AddressKey encodes address as one canonical string for use as a map or store
// key. Strings stay opaque: nothing is split, Unicode-normalized, case-folded or
// path-cleaned, so equal keys are equal identities. The key is a JSON array,
// written as encoding/json writes it with HTML escaping off,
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
//
// A key of up to addressKeyScratchBytes bytes costs one allocation, the string.
func AddressKey(address ResourceAddress) (string, error) {
	var scratch [addressKeyScratchBytes]byte
	key, err := AppendAddressKey(scratch[:0], address)
	if err != nil {
		return "", err
	}
	return string(key), nil
}

// AppendAddressKey appends the AddressKey of address to dst and returns the
// extended slice. It allocates only when dst lacks room for the key; with room
// it allocates nothing. A refused address returns dst unchanged with the error
// AddressKey returns.
func AppendAddressKey(dst []byte, address ResourceAddress) ([]byte, error) {
	if err := ValidateAddress(address); err != nil {
		return dst, err
	}
	head := [...]string{address.Provider, address.Authority, address.Type}
	return appendIdentityKey(dst, AddressKeyVersion, head[:], address.Scope, address.ID), nil
}

// addressKeyScratchBytes sizes the stack buffer a key is built in before its one
// copy to a string. A longer key grows a heap buffer first.
const addressKeyScratchBytes = 512

// appendIdentityKey appends the JSON array [version, head..., [[dimension,
// value], ...], id] with the scope ordered by dimension. The caller has
// validated every string as UTF-8 and the scope as free of repeated dimensions.
func appendIdentityKey(dst []byte, version string, head []string, scope []ScopeEntry, id string) []byte {
	var stack [smallScope]ScopeEntry
	ordered := orderedScope(scope, &stack)
	dst = slices.Grow(dst, identityKeySize(version, head, ordered, id))
	dst = append(dst, '[')
	dst = appendJSONText(dst, version, false)
	for _, s := range head {
		dst = append(dst, ',')
		dst = appendJSONText(dst, s, false)
	}
	dst = append(dst, ',', '[')
	for i, entry := range ordered {
		if i > 0 {
			dst = append(dst, ',')
		}
		dst = append(dst, '[')
		dst = appendJSONText(dst, entry.Dimension, false)
		dst = append(dst, ',')
		dst = appendJSONText(dst, entry.Value, false)
		dst = append(dst, ']')
	}
	dst = append(dst, ']', ',')
	dst = appendJSONText(dst, id, false)
	return append(dst, ']')
}

// identityKeySize is the length of the key when no string needs an escape: the
// room that makes the append allocate once, or not at all.
func identityKeySize(version string, head []string, scope []ScopeEntry, id string) int {
	const (
		versionAndID = 2 // the strings that are not in the head
		quotes       = 2 // around a string
		brackets     = 2 // around an array
		pair         = brackets + quotes*2 + 1
	)
	elements := len(head) + versionAndID // each followed by a comma
	size := brackets + brackets + elements*quotes + elements + len(version) + len(id)
	for _, s := range head {
		size += len(s)
	}
	for _, entry := range scope {
		size += pair + len(entry.Dimension) + len(entry.Value)
	}
	if len(scope) > 1 {
		size += len(scope) - 1
	}
	return size
}

// orderedScope returns scope ordered by dimension without touching it. A small
// scope is ordered in stack; a larger one in a copy.
func orderedScope(scope []ScopeEntry, stack *[smallScope]ScopeEntry) []ScopeEntry {
	if len(scope) > len(stack) {
		return sortedScope(scope)
	}
	ordered := stack[:len(scope)]
	for i, entry := range scope {
		at := i
		for ; at > 0 && ordered[at-1].Dimension > entry.Dimension; at-- {
			ordered[at] = ordered[at-1]
		}
		ordered[at] = entry
	}
	return ordered
}
