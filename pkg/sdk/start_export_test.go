package sdk

import "testing"

// RefuseStartByPanic makes a start that is refused panic with its reason in place of ending the process, until the test
// ends.
func RefuseStartByPanic(t *testing.T) {
	t.Helper()
	previous := cannotStart
	cannotStart = func(_ string, err error) { panic(err.Error()) }
	t.Cleanup(func() { cannotStart = previous })
}
