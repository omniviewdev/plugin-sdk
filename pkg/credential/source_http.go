package credential

import (
	"context"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/credential/internal/httplifetime"
)

// HTTPRequestScope is private SDK wiring, not a fourth Source operation.
// The HTTP context forwards deadlines, cancellation and clean trace identity,
// never caller httptrace hooks, cancellation causes, or other context values.
func (s *liveSource) HTTPRequestScope(caller context.Context) httplifetime.Scope {
	g := s.generation
	call, cancel := g.call(caller, false)
	// Subscribe to the native retirement signal directly. No generation
	// context values are inherited by the request.
	stopRetirement := context.AfterFunc(g.retirement.parent, cancel)
	release := func() { stopRetirement(); cancel() }
	// An abandoned response must not keep registrations after cancellation.
	stopCleanup := context.AfterFunc(call, release)
	handoff := g.handoff(caller, nil)
	return httplifetime.Scope{
		Context: call,
		Release: func() { stopCleanup(); release() },
		Check: func(expiry time.Time) error {
			return handoff.publish(nil, nil, func() error {
				// A bounded call can have copied the earlier start deadline.
				// Release's own cancellation is not loss of source authority.
				if call.Err() == context.DeadlineExceeded {
					return context.DeadlineExceeded
				}
				if !expiry.IsZero() && !expiry.After(g.set.client.clock.Now()) {
					return ErrLeaseExpired
				}
				return nil
			})
		},
	}
}
