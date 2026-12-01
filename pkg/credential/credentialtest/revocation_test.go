package credentialtest //nolint:testpackage // Revoke the fake host's own reference; the plugin applies nothing.

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
)

// startedSource mounts a consumer, binds one lease and starts a generation. It returns the harness and the
// generation's source.
func startedSource(t *testing.T) (*Harness, credential.Source) {
	t.Helper()
	h := Mount(t, "images", credential.PluginOpts{
		Slots: []credential.Slot{{Name: "api", Accepts: []string{credential.TypeBearer}}}})
	lease := credential.Lease{Type: credential.TypeBearer, Material: credential.Bearer([]byte("one")),
		Expiry: credential.Static()}
	if err := h.Bind(t.Context(), map[string][]credential.Lease{"api": {lease}}); err != nil {
		t.Fatal("could not bind the slot")
	}
	var source credential.Source
	if err := h.Start(t.Context(), func(create context.Context) (func(), error) {
		var err error
		source, err = credential.SourceFor(create, "api")
		return nil, err
	}); err != nil {
		t.Fatal("could not start the consumer")
	}
	return h, source
}

// revokeOnTheHostOnly is the first half of a removal: the fake host revokes its own reference and ends
// its open subscriptions, while the plugin has not been told anything yet.
func revokeOnTheHostOnly(h *Harness) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.clearProfileLocked()
}

func revokedByTheHost(err error) bool {
	return !errors.Is(err, credential.ErrSourceRetired) && status.Code(err) == codes.PermissionDenied
}

// A host which revokes the reference of a source ends a parked Recv with the class it refuses with. The SDK's
// adapter carries a SourceError's status class to the plugin (ErrSourceRetired is FailedPrecondition on the
// wire), so a fake host which ended the stream with ErrSourceRetired would show a parked Recv a class which
// is neither of the documented pair, whenever it reached the plugin before the plugin retired the generation.
// Nothing but the host's own end reaches the plugin here, so the outcome does not depend on timing.
func TestHostRevocationReachesAParkedRecvAsPermissionDenied(t *testing.T) {
	h, source := startedSource(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	stream, err := source.Watch(ctx)
	if err != nil {
		t.Fatal("could not open a watch")
	}
	defer stream.Close()
	if first, recvErr := stream.Recv(); recvErr != nil || first.Status != credential.StatusActive {
		t.Fatal("the watch did not start with the current status")
	}
	ended := make(chan error, 1)
	go func() { _, recvErr := stream.Recv(); ended <- recvErr }()
	revokeOnTheHostOnly(h)
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case got := <-ended:
		if !revokedByTheHost(got) {
			t.Fatalf("a revoked reference did not end the parked Recv with PermissionDenied: %v", got)
		}
	case <-timer.C:
		t.Fatal("the host's revocation did not end the parked Recv")
	}
}

// Before the plugin applies a revocation the host refuses every call on the source with PermissionDenied;
// once the plugin has applied it every call fails with ErrSourceRetired. A call which races the change gets
// one or the other, so the two are the documented set for Get, Invalidate and Watch alike.
func TestCallsBeforeAndAfterThePluginAppliesARevocation(t *testing.T) {
	h, source := startedSource(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	delivered, err := source.Get(ctx)
	if err != nil {
		t.Fatal("could not get the current lease")
	}
	defer delivered.Wipe()
	calls := map[string]func() error{
		"get": func() error {
			l, getErr := source.Get(ctx)
			l.Wipe()
			return getErr
		},
		"invalidate": func() error { return source.Invalidate(ctx, delivered, credential.TargetRejected) },
		"watch": func() error { // A stream reports a refusal on its first Recv; opening it can only be refused locally.
			stream, watchErr := source.Watch(ctx)
			if watchErr != nil {
				return watchErr
			}
			defer stream.Close()
			_, recvErr := stream.Recv()
			return recvErr
		},
	}
	revokeOnTheHostOnly(h)
	for name, call := range calls {
		if got := call(); !revokedByTheHost(got) {
			t.Fatalf("%s: before the plugin applied the revocation the host did not refuse with PermissionDenied: %v",
				name, got)
		}
	}
	if err = h.Remove(ctx); err != nil {
		t.Fatal("could not remove the profile")
	}
	for name, call := range calls {
		if got := call(); !errors.Is(got, credential.ErrSourceRetired) {
			t.Fatalf("%s: after the plugin applied the revocation the call did not fail with ErrSourceRetired: %v",
				name, got)
		}
	}
}
