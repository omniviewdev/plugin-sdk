package credential //nolint:testpackage // The broker of the fixture's client.

import (
	"context"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/internal/brokerbind"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
)

// The credential callback is bound over the same broker as the others, and waits its turn like them.
func TestTheCredentialBindWaitsForTheBrokerNoLongerThanItsContext(t *testing.T) {
	clock := timeutil.NewFakeClock()
	f := newBrokerFixture(t, clock, testOpts(clock))
	handshake(t, f.client)
	release, err := brokerbind.Lock(t.Context(), f.client.broker)
	require.NoError(t, err)
	defer release()
	before := f.client.broker.NextId()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		stop, bindErr := f.client.ServeCredentials(ctx, rejectCallbacks{})
		if stop != nil {
			stop()
		}
		done <- bindErr
	}()
	for brokerbind.Users(f.client.broker) < 2 {
		select {
		case bindErr := <-done:
			t.Fatalf("bound while another bind held the broker: %v", bindErr)
		default:
			runtime.Gosched()
		}
	}
	cancel()

	require.Equal(t, codes.Canceled, status.Code(<-done))
	require.Equal(t, before+1, f.client.broker.NextId(), "the bind that never had the broker took an id of it")
}
