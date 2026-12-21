// Package pointread carries a source open's feature announcement into controller dispatch.
package pointread

import "context"

type key struct{}

// Withhold marks a source opened by a host that did not announce point reads. The
// controller reads its scope as a collection, as that host expects.
func Withhold(ctx context.Context) context.Context {
	return context.WithValue(ctx, key{}, true)
}

// Withheld reports whether Withhold marked ctx.
func Withheld(ctx context.Context) bool {
	withheld, _ := ctx.Value(key{}).(bool)
	return withheld
}
