package link

// ValidateConnectionKeys refuses the keys that a connection may not hold before it connects: the keys that a plugin
// lists with a connection (types.Connection.Keys), which it reads from its own configuration without a call to the
// target. They are refused when the connection holds more than [MaxConnectionKeys], when a key has a kind that is not
// a core kind, when a value is not one that its kind accepts, or when two keys are one: the same kind and the same
// value in two spellings. A kind that a plugin adds is no exception: its kinds travel in its catalog, which a
// connection that is not connected has not sent. The keys of a catalog (Catalog.ConnectionKeys) may use them.
//
// The error wraps [ErrInvalid]. It names the key by its place in the list and by its kind, and never holds a value.
func ValidateConnectionKeys(keys []ConnectionKey) error {
	if len(keys) == 0 {
		return nil
	}
	if len(keys) > MaxConnectionKeys {
		return invalidf("a connection holds at most %d keys: key %d is over", MaxConnectionKeys, MaxConnectionKeys)
	}
	table := Core()
	for i, key := range keys {
		if _, ok := table.Lookup(key.Kind); ok {
			continue
		}
		if len(key.Kind) > MaxKindNameBytes {
			return invalidf("key %d of the connection: the kind is not a core kind, and only core kinds are listed", i)
		}
		return invalidf(
			"key %d of the connection: the kind %q is not a core kind, and only core kinds are listed",
			i,
			key.Kind,
		)
	}
	return validateConnectionKeys(keys, table)
}
