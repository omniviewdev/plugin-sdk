package credentialtest //nolint:testpackage // Hold the fake host's recorder, not the real SDK source or its locks.

import (
	"context"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialhttp"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/internal/httplifetime"
)

// This witness delegates everything to a real SourceFor result, including its
// unforgeable, in-module lifetime. Each real Invalidate starts waiting on Done
// after claiming its share of the in-flight report. No result, time, receipt,
// bind or authorization decision is substituted by the witness.
type nativeHTTPSource interface {
	credential.Source
	HTTPRequestScope(context.Context) httplifetime.Scope
}

type rejectionWitness struct {
	nativeHTTPSource
	joined   chan<- struct{}
	overflow func() // Called when more waiters join than the test provisioned.
}

type observedWait struct {
	context.Context
	once     sync.Once
	joined   chan<- struct{}
	overflow func()
}

// The witness never blocks the SDK: a surplus waiter is a reported failure, not a hang.
func (c *observedWait) Done() <-chan struct{} {
	c.once.Do(func() {
		select {
		case c.joined <- struct{}{}:
		default:
			c.overflow()
		}
	})
	return c.Context.Done()
}

func (s rejectionWitness) Invalidate(ctx context.Context, l credential.Lease, reason credential.RejectionReason) error {
	return s.nativeHTTPSource.Invalidate(&observedWait{Context: ctx, joined: s.joined, overflow: s.overflow}, l, reason)
}

func startRejectingTransport(
	ctx context.Context, t *testing.T, h *Harness, target *httptest.Server, joined chan<- struct{},
) *credentialhttp.Transport {
	t.Helper()
	leases := make([]credential.Lease, 0, 2)
	for _, v := range []string{"original", "replacement"} {
		leases = append(leases, credential.Lease{Type: credential.TypeBearer, Expiry: credential.Static(),
			Material: credential.Bearer([]byte(v))})
	}
	if err := h.Bind(ctx, map[string][]credential.Lease{"api": leases}); err != nil {
		t.Fatal("could not attach scripted revisions")
	}
	roots := x509.NewCertPool()
	roots.AddCert(target.Certificate())
	var tr *credentialhttp.Transport
	err := h.Start(ctx, func(create context.Context) (func(), error) {
		source, lookup := credential.SourceFor(create, "api")
		if lookup != nil {
			return nil, lookup
		}
		native, ok := source.(nativeHTTPSource)
		if !ok {
			return nil, credentialhttp.ErrConfiguration
		}
		overflow := func() { t.Error("more rejection waiters joined than requests were started") }
		witness := rejectionWitness{native, joined, overflow}
		var transportErr error
		tr, transportErr = credentialhttp.NewBearerTransport(witness, target.URL, credentialhttp.WithRootCAs(roots))
		return tr.CloseIdleConnections, transportErr
	})
	if err != nil {
		t.Fatal("could not create a live managed HTTP consumer")
	}
	return tr
}

func sendsReplacement(ctx context.Context, tr *credentialhttp.Transport, origin string) bool {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, origin, nil)
	if err != nil {
		return false
	}
	resp, err := tr.RoundTrip(r)
	if err != nil {
		return false
	}
	return resp.Body.Close() == nil && resp.StatusCode == http.StatusNoContent
}

func rejectionTarget(
	ctx context.Context, t *testing.T, arrived chan<- struct{}, respond <-chan struct{},
) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer original":
			select {
			case arrived <- struct{}{}: // Buffered for every worker.
			default:
				t.Error("more original-revision requests arrived than workers were started")
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			select {
			case <-respond:
				w.WriteHeader(http.StatusUnauthorized)
			case <-ctx.Done():
				t.Error("target never received the signal to reject the original revision")
			}
		case "Bearer replacement":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	})
}

func TestTenOverlappingHTTPRejectionsShareOneHostCall(t *testing.T) {
	const clients = 10
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	h := Mount(t, "images", credential.PluginOpts{
		Slots: []credential.Slot{{Name: "api", Accepts: []string{credential.TypeBearer}}},
	})
	arrived, joined := make(chan struct{}, clients), make(chan struct{}, clients)
	respond := make(chan struct{})
	target := httptest.NewTLSServer(rejectionTarget(ctx, t, arrived, respond))
	t.Cleanup(target.Close)
	signal := sync.OnceFunc(func() { close(respond) })
	t.Cleanup(signal)
	tr := startRejectingTransport(ctx, t, h, target, joined)
	results := make(chan bool, clients)
	var workers sync.WaitGroup
	for range clients {
		workers.Go(func() { results <- sendsReplacement(ctx, tr, target.URL) })
	}
	done := make(chan struct{})
	go func() { workers.Wait(); close(done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("timed out joining the ten credential HTTP workers")
		}
	})
	awaitAll := func(ch <-chan struct{}, event string) {
		t.Helper()
		for range clients {
			select {
			case <-ch:
			case <-ctx.Done():
				t.Fatalf("timed out waiting for %s", event)
			}
		}
	}
	awaitAll(arrived, "ten authenticated requests with the original revision")
	h.eventsMu.Lock() // Don't let the first host Invalidate complete while the other callers join it.
	resume := sync.OnceFunc(h.eventsMu.Unlock)
	t.Cleanup(resume)
	signal()
	awaitAll(joined, "ten waiters for the shared SDK rejection report")
	resume()
	for range clients {
		select {
		case ok := <-results:
			if !ok {
				t.Fatal("request did not retry with the replacement revision")
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for retry responses")
		}
	}
	if h.Count(Call{Method: MethodInvalidate, Slot: "api", Revision: 1}) != 1 ||
		h.Count(Call{Method: MethodGet, Slot: "api", Revision: 1}) != clients ||
		h.Count(Call{Method: MethodGet, Slot: "api", Revision: 2}) != clients || len(h.Calls()) != 2*clients+1 {
		t.Fatal("ten independent acquires did not coalesce into one authenticated host Invalidate")
	}
}
