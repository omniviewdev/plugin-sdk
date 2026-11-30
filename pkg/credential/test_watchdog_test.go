package credential //nolint:testpackage // Synchronization for the private transport fixtures.

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// Only a deadlock watchdog: a successful verdict always comes from the named
// channel event, never from elapsed wall time.
const testWatchdog = 2 * time.Second

func awaitValue[T any](t *testing.T, ch <-chan T, event string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(testWatchdog):
		t.Fatalf("timed out waiting for %s", event)
		var zero T
		return zero
	}
}

func awaitSignal(t *testing.T, ch <-chan struct{}, event string) {
	t.Helper()
	awaitValue(t, ch, event)
}

// A gRPC or native fixture worker must return normally, even on its watchdog.
// Report any watchdog on the test goroutine, after the fixture has shut down.
type workerWait func(<-chan struct{}, string) error

func workerSignals(t *testing.T) workerWait {
	t.Helper()
	var mu sync.Mutex
	var pending sync.WaitGroup
	var failures []error
	var closed bool
	t.Cleanup(func() {
		mu.Lock()
		closed = true
		mu.Unlock()
		pending.Wait() // Every registered wait has now published its diagnostic.
		for _, err := range failures {
			t.Error(err)
		}
	})
	return func(ch <-chan struct{}, event string) error {
		mu.Lock()
		if closed {
			mu.Unlock()
			return fmt.Errorf("fixture already closed before %s", event)
		}
		pending.Add(1)
		mu.Unlock()
		defer pending.Done()
		select {
		case <-ch:
			return nil
		case <-time.After(testWatchdog):
			err := fmt.Errorf("timed out waiting for %s", event)
			mu.Lock()
			failures = append(failures, err)
			mu.Unlock()
			return err
		}
	}
}
