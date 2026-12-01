package author_test

import (
	"errors"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialtest"
)

// A replacement whose parent a withdrawal denied before the move ends the binding unbound, whether the
// harness reaches it with Advance or with Rotate: nothing is announced as active, the rest of the script is
// dropped, and Get is refused. Advance once announced the undeliverable replacement and went on to the
// next lease, so the same script ended differently under the two.
func TestAdvanceAndRotateEndAReplacementOfAWithdrawnParentTheSameWay(t *testing.T) {
	for _, tc := range []struct {
		name string
		move func(*testing.T, *credentialtest.Harness)
	}{
		{"advance", func(_ *testing.T, h *credentialtest.Harness) { h.Advance(10 * time.Second) }},
		{"rotate", func(t *testing.T, h *credentialtest.Harness) { providerOK(t, "rotate", h.Rotate("child")) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := bearerConsumer(t, "parent", "child")
			ctx := providerContext(t)
			due := h.Now().Add(10 * time.Second)
			parent := token("parent")
			parent.Handle = []byte("handle-parent")
			current, middle, last := token("current"), token("middle"), token("last")
			current.RenewAfter, middle.RenewAfter = due, due
			middle.ParentLeases = [][]byte{parent.Handle}
			providerOK(t, "bind", h.Bind(ctx, map[string][]credential.Lease{
				"parent": {parent}, "child": {current, middle, last}}))
			live := startSources(ctx, t, h, "parent", "child")
			stream, err := live["child"].Watch(ctx)
			providerOK(t, "watch", err)
			t.Cleanup(func() { _ = stream.Close() })
			expectWatch(t, stream, 1, credential.StatusActive)
			providerOK(t, "withdraw the parent", h.Withdraw("parent"))

			tc.move(t, h)

			expectWatch(t, stream, 3, credential.StatusUnbound) // Never an active revision 2 or 3 first.
			l, err := live["child"].Get(ctx)
			l.Wipe()
			if !errors.Is(err, credential.ErrCredentialRequired) {
				t.Fatalf("a replacement whose parent was withdrawn was delivered: %v", err)
			}
		})
	}
}
