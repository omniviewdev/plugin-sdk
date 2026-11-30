package author_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialtest"
)

// getUntilItFails calls Get in a loop and reports only through channels, so a goroutine of its own never
// fails the test: it announces its first call, then the error which ends it.
func getUntilItFails(ctx context.Context, source credential.Source, started chan<- struct{}, ended chan<- error) {
	announced := false
	for {
		l, err := source.Get(ctx)
		l.Wipe()
		if !announced {
			announced = true
			started <- struct{}{}
		}
		if err != nil {
			ended <- err
			return
		}
	}
}

// revokeAmidGets starts getters on the source, removes the profile once each has made a call, and returns
// the error which ended every one of them.
func revokeAmidGets(
	ctx context.Context, t *testing.T, h *credentialtest.Harness, source credential.Source, getters int,
) []error {
	t.Helper()
	started, ended := make(chan struct{}, getters), make(chan error, getters)
	for range getters {
		go getUntilItFails(ctx, source, started, ended)
	}
	for range getters {
		waitProviderEvent(t, started, "a getter's first Get")
	}
	providerOK(t, "remove", h.Remove(ctx))
	errs := make([]error, 0, getters)
	for range getters {
		select {
		case err := <-ended:
			errs = append(errs, err)
		case <-time.After(providerWatchdog):
			t.Fatal("a getter did not stop after its source was revoked")
		}
	}
	return errs
}

// A Get which races the host's revocation of its source ends with one of the two documented errors:
// ErrSourceRetired, or a gRPC PermissionDenied status when the host's refusal of the reference reaches it
// before the plugin applied the change. A caller cannot tell which comes first, so the test accepts the pair
// and not a value; once the revocation is complete every call is ErrSourceRetired.
func TestGetRacingARevocationEndsWithTheDocumentedPair(t *testing.T) {
	const rounds, getters = 15, 4
	ctx := providerContext(t)
	tally := make(map[string]int)
	for range rounds {
		h := bearerConsumer(t, "api")
		providerOK(t, "bind", h.Bind(ctx, map[string][]credential.Lease{"api": {token("a")}}))
		source := startSource(ctx, t, h, "api")
		for _, err := range revokeAmidGets(ctx, t, h, source, getters) {
			switch {
			case errors.Is(err, credential.ErrSourceRetired):
				tally["ErrSourceRetired"]++
			case status.Code(err) == codes.PermissionDenied:
				tally["PermissionDenied"]++
			default:
				t.Fatalf("a Get racing the revocation ended with neither ErrSourceRetired nor PermissionDenied: %v", err)
			}
		}
		l, err := source.Get(ctx)
		l.Wipe()
		if !errors.Is(err, credential.ErrSourceRetired) {
			t.Fatalf("a Get after the revocation was complete did not fail with ErrSourceRetired: %v", err)
		}
	}
	t.Logf("%d getters over %d rounds ended with %v", getters*rounds, rounds, tally)
}
