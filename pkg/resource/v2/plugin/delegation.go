package plugin

import (
	"context"
	"crypto/sha256"
	"sync"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/resource/v2/internal/delegation"
)

// ConnectionBinder binds one call's delegation to its context. The process-wide
// hostconnections.Binding is the one implementation; this package cannot import it.
// The context it returns carries the owner's connection for that call and ends with the
// context it was given.
type ConnectionBinder interface {
	Context(ctx context.Context, owner string, route resourcev2.AccessRoute, token []byte) (context.Context, error)
	// PlanContext is Context for a plan: the connection it carries reads and refuses every write.
	PlanContext(ctx context.Context, owner string, route resourcev2.AccessRoute, token []byte) (context.Context, error)
}

// BindConnections installs the process-wide binding that delegated actions run under.
// Without one, a delegated action is refused before its provider runs.
func (p *GRPCPlugin) BindConnections(binder ConnectionBinder) { p.connections = binder }

// delegations holds the tokens of the calls in flight. A token is the host's grant for one
// call: while that call runs, no second call may present it, whatever its action or route.
// Only a digest is kept, so the registry never holds a token's bytes.
type delegations struct {
	mu     sync.Mutex
	active map[[sha256.Size]byte]struct{}
}

// enter registers a call's token and returns the function that retires it. A token that
// is already in flight is a replay and is refused with the one inactive-delegation error.
func (d *delegations) enter(token []byte) (func(), error) {
	key := sha256.Sum256(token)
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, replayed := d.active[key]; replayed {
		return nil, resourcev2.DelegationNotActive()
	}
	if d.active == nil {
		d.active = make(map[[sha256.Size]byte]struct{})
	}
	d.active[key] = struct{}{}
	return func() {
		d.mu.Lock()
		delete(d.active, key)
		d.mu.Unlock()
	}, nil
}

// checkDispatchPin runs before either peer consults the consumer's catalog. Planning
// may be tokenless; dispatch of a pinned owner declaration may not.
func checkDispatchPin(in resourcev2.ActionRequest) error {
	if in.Delegated() && in.ExpectedDescriptor == nil {
		return invalid("a delegated action is a pinned finite action")
	}
	if in.ExpectedDescriptor != nil && in.ExpectedDescriptor.ConnectionOwner != "" && in.DelegationToken == nil {
		return resourcev2.DelegationNotActive()
	}
	return nil
}

// bindDelegation runs a delegated action under its own delegation and no other. The owner
// and the route are the descriptor's and the request's, never a plugin's choice: the
// bound client serves that one owner and that one route, and ends with the call.
// The operation context ends the binding. The caller retires the replay guard on return.
func (s *server) bindDelegation(
	ctx context.Context, in resourcev2.ActionRequest, descriptor *sdkaction.Descriptor, plan bool,
) (context.Context, func(), error) {
	if err := resourcev2.CheckActionDelegation(in, descriptor); err != nil {
		return nil, nil, err
	}
	if !in.Delegated() {
		return ctx, func() {}, nil
	}
	if s.connections == nil {
		return nil, nil, resourcev2.DelegationNotActive()
	}
	retire, err := s.delegations.enter(in.DelegationToken)
	if err != nil {
		return nil, nil, err
	}
	bind := s.connections.Context
	if plan {
		bind = s.connections.PlanContext
	}
	bound, err := bind(ctx, descriptor.ConnectionOwner, in.Route, in.DelegationToken)
	if err != nil {
		retire()
		return nil, nil, resourcev2.DelegationNotActive()
	}
	return delegation.Bind(bound, descriptor.ConnectionOwner, in.Route.Connection, in.Action, in.OperationID), retire, nil
}
