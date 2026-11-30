// Package httplifetime links the SDK's HTTP exchange to its source. Its
// types are internal so wrapping a public Source cannot forge this authority.
package httplifetime

import (
	"context"
	"time"
)

// Scope borrows cancellation, not authority to change a binding or its clock.
// Release unregisters this request only. Check consults the original source
// even after Release. A nonzero expiry adds the source's finite-lease fence.
type Scope struct {
	Context context.Context
	Release context.CancelFunc
	Check   func(expiry time.Time) error
}
