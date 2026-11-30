package credentialtest

import (
	"net/http"
	"slices"
	"sync"
)

// Target returns an HTTP handler that sends the scripted final statuses, one
// per network request. Use it with httptest.NewTLSServer and the adapter's
// explicit test root. Extra requests fail the test; the handler records only
// a Target event and never reads or records an Authorization header or URL.
func (h *Harness) Target(statuses ...int) http.Handler {
	h.t.Helper()
	for _, code := range statuses {
		if code < 200 || code > 599 {
			h.t.Fatal("invalid scripted credential target status")
		}
	}
	remaining := slices.Clone(statuses)
	var mu sync.Mutex
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		h.record(Call{Method: MethodTarget})
		if len(remaining) == 0 {
			mu.Unlock()
			h.t.Error("unexpected request after credential target script ended")
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		code := remaining[0]
		remaining = remaining[1:]
		mu.Unlock()
		w.WriteHeader(code)
	})
}
