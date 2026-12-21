// Package delegation carries the server's binding into controller dispatch without a bearer.
package delegation

import "context"

type key struct{}

type invocation struct {
	owner, connection, action, operation string
	done                                 <-chan struct{}
}

// Bind marks only the operation for which the server installed a borrowed client.
func Bind(ctx context.Context, owner, connection, action, operation string) context.Context {
	return context.WithValue(ctx, key{}, invocation{owner, connection, action, operation, ctx.Done()})
}

// Active checks the original lifetime even if a caller detached cancellation.
func Active(ctx context.Context, owner, connection, action, operation string) bool {
	call, ok := ctx.Value(key{}).(invocation)
	if !ok || call.owner != owner || call.connection != connection ||
		call.action != action || call.operation != operation {
		return false
	}
	select {
	case <-call.done:
		return false
	default:
		return true
	}
}
