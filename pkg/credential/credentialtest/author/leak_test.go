package author_test

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Count identities, not just a process-wide delta: an unrelated goroutine
// exiting cannot hide a leaked worker. Do not dump stacks, request data or args.
func workerStacks() map[uint64]string {
	buf := make([]byte, 64<<10)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	workers := make(map[uint64]string)
	for stack := range strings.SplitSeq(strings.TrimSpace(string(buf)), "\n\n") {
		header, frames, ok := strings.Cut(stack, "\n")
		if !ok {
			continue
		}
		fields := strings.Fields(header)
		id, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			panic("unrecognized goroutine header")
		}
		top, _, _ := strings.Cut(frames, "\n")
		if args := strings.LastIndexByte(top, '('); args >= 0 {
			top = top[:args]
		}
		for frame := range strings.SplitSeq(frames, "\n") {
			if strings.HasPrefix(frame, "github.com/hashicorp/go-plugin.") {
				// Only the first go-plugin frame may match; never allow all
				// goroutines from a package, connection or startup function.
				if strings.HasPrefix(frame, "github.com/hashicorp/go-plugin.copyChan(") {
					top = "github.com/hashicorp/go-plugin.copyChan"
				}
				break
			}
		}
		workers[id] = top
	}
	return workers
}

func newWorkers(baseline map[uint64]string) []string {
	var extra []string
	for id, frame := range workerStacks() {
		if _, existed := baseline[id]; !existed && frame != "github.com/hashicorp/go-plugin.copyChan" {
			extra = append(extra, fmt.Sprintf("%d:%s", id, frame))
		}
	}
	slices.Sort(extra)
	return extra
}

// How often a lingering worker is looked for again; not a bound on how long it may live.
const workerPollInterval = 5 * time.Millisecond

func countWorkerLifetime(t *testing.T) func() {
	t.Helper()
	before := workerStacks()
	t.Cleanup(func() {
		// The synchronization is observing each worker's actual exit. A live but
		// already-unblocked runtime worker may still need its scheduling turn, so
		// the first check is immediate and later ones are paced: every stack
		// capture stops the world. The deadline is a hang guard, not a verdict.
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		pace := time.NewTicker(workerPollInterval)
		defer pace.Stop()
		for {
			extra := newWorkers(before)
			if len(extra) == 0 {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatalf("timed out waiting for managed HTTP, credential and broker workers to exit: %v", extra)
			case <-pace.C:
			}
		}
	})
	return func() {
		if len(newWorkers(before)) == 0 {
			t.Error("live credential session had no observable workers")
		}
	}
}
