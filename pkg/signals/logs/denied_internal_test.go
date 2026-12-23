package logs

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// Asking again does not give a permission: a source that was refused fails at once.
func TestADeniedSourceFailsAtOnce(t *testing.T) {
	class, permanent := classifyFailure(signals.Denied(nil))
	require.Equal(t, "denied", class)
	require.True(t, permanent)
}
