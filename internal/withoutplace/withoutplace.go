// Package withoutplace marks a call of a host that cannot read which account a connection reaches.
package withoutplace

import "context"

type key struct{}

func Mark(ctx context.Context) context.Context { return context.WithValue(ctx, key{}, true) }

func Marked(ctx context.Context) bool { return ctx.Value(key{}) != nil }
