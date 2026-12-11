// Package settingswire carries compatibility limits from the RPC adapter into
// settings transactions, where schema changes and writes are serialized.
package settingswire

import (
	"context"
	"errors"
)

type legacyKey struct{}

// WithLegacy marks an RPC that did not announce native-managed settings support.
func WithLegacy(ctx context.Context) context.Context {
	return context.WithValue(ctx, legacyKey{}, true)
}

// IsLegacy reports whether the wire adapter limited this transaction to ordinary settings.
func IsLegacy(ctx context.Context) bool { return ctx.Value(legacyKey{}) != nil }

// ErrNativeOverrides refuses whole-table replacement by a legacy peer. A
// proposal may omit persisted native entries even if none have been loaded yet.
var ErrNativeOverrides = errors.New("replacing these connection settings requires native-managed settings support")
