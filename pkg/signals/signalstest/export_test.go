package signalstest

import "time"

// SetPatience makes the kit wait for a call that does not return for d, and returns what puts the wait back. A test
// of a provider that never returns shortens it, since that provider is failed by it however long it is.
func SetPatience(d time.Duration) func() {
	was := patience
	patience = d
	return func() { patience = was }
}
