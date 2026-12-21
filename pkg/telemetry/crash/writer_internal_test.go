package crash

import (
	"runtime"
	"testing"
)

func TestWriterEvidenceProfileExhausted(t *testing.T) {
	var pcs [8]uintptr
	n := runtime.Callers(1, pcs[:])
	r := writerReport{Callback: writerStack(pcs[:n])}
	// A zero-sized budget cannot hold even this goroutine. The runtime
	// returns the required capacity, not a number of usable stack records.
	r.profile(nil)
	if !r.Truncated || len(r.Stacks) != 0 ||
		len(r.Callback) == 0 || r.Callback[0] != "crash.TestWriterEvidenceProfileExhausted" {
		t.Fatalf("expected a truncated callback-only snapshot: %+v", r)
	}
}
