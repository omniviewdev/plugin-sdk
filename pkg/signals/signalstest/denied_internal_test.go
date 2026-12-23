package signalstest

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// The host reads the code of the kind, whatever status the provider wrapped in it.
func TestATypedErrorIsReportedAsItsKind(t *testing.T) {
	err := signals.Denied(status.Error(codes.Unauthenticated, "no"))
	require.Equal(t, codes.PermissionDenied.String(), kindOf(err))
}
