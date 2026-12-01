package plugin

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// relayAncillaryEvents carries every watch the ancillary service serves
// (connections, actions, scope values). What it owes its producer and its reader
// is pinned on the relay itself: a relay chooses among channels that are ready
// together at random, so a test that goes through a stream sees the order it
// must get right only now and then, where these tests arrange it every time.

// A producer that queues events and returns leaves the relay its events and its
// result ready together, and each time round it takes either first, at random. A
// relay that stops at the result drops what is still queued; with 64 events
// queued it delivers all of them that way with probability 2^-64, and the relay
// that drains after the result delivers all of them, in order, every time.
func TestRelayDeliversWhatTheProducerLeftPendingWhenItReturns(t *testing.T) {
	failed := resourcev2.NewError("UNAVAILABLE", "producer failed")
	for _, tc := range []struct {
		name     string
		produced error
	}{
		{"a producer that finished", nil},
		{"a producer that failed", failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const queued = 64
			events := make(chan int, queued)
			for i := range queued {
				events <- i
			}
			done := make(chan error, 1)
			done <- tc.produced
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var delivered []int
			result := make(chan error, 1)
			go func() {
				result <- relayAncillaryEvents(
					ctx, cancel, events, done,
					func(v int) error { delivered = append(delivered, v); return nil },
					func(err error) error { return err },
					"test",
				)
			}()
			err := awaitEvent(t, result, "relay returning")
			want := make([]int, queued)
			for i := range want {
				want[i] = i
			}
			if !slices.Equal(delivered, want) {
				t.Fatalf("relay delivered %d of the %d events queued before its producer returned: %v", len(delivered), queued, delivered)
			}
			if !errors.Is(err, tc.produced) {
				t.Fatalf("relay ended with %v, want how its producer ended: %v", err, tc.produced)
			}
		})
	}
}

// A relay that stops before its producer does (its reader is gone, or its context
// ended) cancels the producer and then waits for it: the stream is not over, and
// the provider's work is not released, until the provider has returned.
func TestRelayJoinsItsProducerWhenItStopsFirst(t *testing.T) {
	events := make(chan int, 1)
	events <- 1
	done := make(chan error) // the producer is still running: it has nothing to report yet
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sending := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		result <- relayAncillaryEvents(
			ctx, cancel, events, done,
			func(int) error { close(sending); return resourcev2.NewError("UNAVAILABLE", "reader gone") },
			func(err error) error { return err },
			"test",
		)
	}()
	// The relay is past its choice among channels once it is sending, so what it does
	// next is decided by what it owes its producer and by nothing else.
	awaitEvent(t, sending, "relay sending")
	select {
	case done <- nil: // the producer returns, and the relay takes its result: it was waiting
	case err := <-result:
		t.Fatalf("relay returned (%v) while its producer was still running", err)
	case <-time.After(scopeWatchGuard):
		t.Fatal("relay neither took the result of its producer nor returned")
	}
	err := awaitEvent(t, result, "relay returning")
	if got := status.Code(err); got != codes.Unavailable {
		t.Fatalf("relay ended with %v, want the failure of its reader", err)
	}
	if ctx.Err() == nil {
		t.Fatal("relay did not cancel its producer")
	}
}
