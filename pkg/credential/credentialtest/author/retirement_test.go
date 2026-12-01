package author_test

import (
	"errors"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialtest"
)

// credential.SourceError documents two permanent failures: ErrSourceRetired
// once the generation was removed or rebound, and an Unauthenticated status
// once the authenticated bind itself ended. Each source operation started
// after the change reports the one which applies. A Recv already parked when
// the host revokes the source is the other case, covered by
// TestOpenWatchEndsWithTheContractOfWhatWasLost: it may end with PermissionDenied too.
func TestSourceReportsRetiredGenerationDifferentlyFromLostBind(t *testing.T) {
	ctx := providerContext(t)
	for _, tc := range []struct {
		name    string
		retire  func(*testing.T, *credentialtest.Harness)
		retired bool
	}{
		{"removed profile", func(t *testing.T, h *credentialtest.Harness) { providerOK(t, "remove", h.Remove(ctx)) }, true},
		{"rebound profile", func(t *testing.T, h *credentialtest.Harness) {
			providerOK(t, "rebind", h.Bind(ctx, map[string][]credential.Lease{"api": {token("b")}}))
		}, true},
		{"lost bind", func(_ *testing.T, h *credentialtest.Harness) { h.Retire() }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := bearerConsumer(t, "api")
			providerOK(t, "bind", h.Bind(ctx, map[string][]credential.Lease{"api": {token("a")}}))
			source := startSource(ctx, t, h, "api")
			tc.retire(t, h)
			l, getErr := source.Get(ctx)
			l.Wipe()
			_, watchErr := source.Watch(ctx)
			invalidateErr := source.Invalidate(ctx, credential.Lease{}, credential.TargetRejected)
			for _, err := range []error{getErr, watchErr, invalidateErr} {
				switch {
				case err == nil:
					t.Fatal("a source served after losing its authority")
				case tc.retired && (!errors.Is(err, credential.ErrSourceRetired) ||
					status.Code(err) != codes.FailedPrecondition):
					t.Fatal("a removed or rebound source did not report ErrSourceRetired")
				case !tc.retired && (errors.Is(err, credential.ErrSourceRetired) ||
					status.Code(err) != codes.Unauthenticated):
					t.Fatal("a source whose bind ended did not report Unauthenticated")
				}
			}
		})
	}
}
