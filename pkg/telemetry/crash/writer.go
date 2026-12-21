package crash

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/flight"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/live"
)

const (
	maxWriterGoroutines = 1024
	maxWriterStacks     = 32
	maxWriterDepth      = 16
)

type writerReport struct {
	At         time.Time  `json:"at"`
	Connection uint64     `json:"connection"`
	Class      string     `json:"class"`
	Callback   []string   `json:"callback"`
	Stacks     [][]string `json:"stacks,omitempty"`
	Truncated  bool       `json:"truncated"`
}

// SaveWriterEvidence saves a local-only transport snapshot. This is not a
// crash session: the crash collector must never enqueue it for upload.
func SaveWriterEvidence(
	dir string, state *live.State, generation uint64, at time.Time, ordinal uint64, class string, pcs []uintptr,
) {
	if class != "timeout" && class != "closed" && class != "io" {
		return
	}
	r := writerReport{At: at, Connection: ordinal, Class: class, Callback: writerStack(pcs)}
	// GoroutineProfile is all-or-nothing. Avoid an unbounded retry allocation
	// under overload; the transport callback stack is independent of this cap.
	r.profile(make([]runtime.StackRecord, maxWriterGoroutines))
	data, err := json.Marshal(r)
	if err != nil {
		return
	}
	state.PublishLocal(generation, func() {
		// Fixed slots also bound the directory across concurrent plugin processes.
		slot := int(at.UnixNano() % flight.DefaultMaxFiles)
		for i := range flight.DefaultMaxFiles {
			path := filepath.Join(dir, fmt.Sprintf("writer-%d.evidence", i))
			if i == slot {
				_ = writeAtomic(dir, path, data)
				continue
			}
			info, statErr := os.Lstat(path)
			if statErr == nil && info.Mode().IsRegular() && at.Sub(info.ModTime()) > flight.DefaultMaxAge {
				_ = os.Remove(path)
			}
		}
	})
}

func (r *writerReport) profile(records []runtime.StackRecord) {
	n, ok := runtime.GoroutineProfile(records)
	r.Truncated = !ok || n > maxWriterStacks
	if !ok {
		return
	}
	r.Stacks = make([][]string, min(n, maxWriterStacks))
	for i := range r.Stacks {
		r.Stacks[i] = writerStack(records[i].Stack())
	}
}

// Only compiler function identifiers survive. In particular, reject generic
// instantiations (which can include paths and struct tags) before stripping
// the import path. Never format PCs, source locations or goroutine headers.
var writerSymbol = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*(\.\(\*?[a-zA-Z_][a-zA-Z0-9_]*\))?(\.[a-zA-Z0-9_]+)+$`)

func writerStack(pcs []uintptr) []string {
	frames := runtime.CallersFrames(pcs)
	var stack []string
	for len(stack) < maxWriterDepth {
		frame, more := frames.Next()
		name := frame.Function
		if !strings.ContainsAny(name, "[]") {
			name = name[strings.LastIndexByte(name, '/')+1:]
			if len(name) <= 96 && writerSymbol.MatchString(name) {
				stack = append(stack, name)
			}
		}
		if !more {
			break
		}
	}
	return stack
}
