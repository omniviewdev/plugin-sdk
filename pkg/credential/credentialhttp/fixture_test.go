package credentialhttp_test

import (
	"context"
	"crypto/x509"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialhttp"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialtest"
)

const watchdog = 10 * time.Second

func mount(t *testing.T) *credentialtest.Harness {
	t.Helper()
	return credentialtest.Mount(t, "httpconsumer", credential.PluginOpts{Slots: []credential.Slot{{Name: "api",
		Accepts: []string{credential.TypeBearer, credential.TypeBasic, credential.TypeOAuthTokenSet}}}})
}

func bounded(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), watchdog)
	t.Cleanup(cancel)
	return ctx
}

type constructor func(credential.Source, string, ...credentialhttp.Option) (*credentialhttp.Transport, error)

func start(t *testing.T, h *credentialtest.Harness, origin string, makeTransport constructor,
	leases []credential.Lease, opts ...credentialhttp.Option,
) *credentialhttp.Transport {
	t.Helper()
	ctx := bounded(t)
	if err := h.Bind(ctx, map[string][]credential.Lease{"api": leases}); err != nil {
		t.Fatal("could not attach test source")
	}
	var tr *credentialhttp.Transport
	err := h.Start(ctx, func(create context.Context) (func(), error) {
		source, err := credential.SourceFor(create, "api")
		if err != nil {
			return nil, err
		}
		tr, err = makeTransport(source, origin, opts...)
		if err != nil {
			return nil, err
		}
		return tr.CloseIdleConnections, nil
	})
	if err != nil {
		t.Fatal("could not start HTTP consumer")
	}
	return tr
}

func trust(s *httptest.Server) credentialhttp.Option {
	pool := x509.NewCertPool()
	pool.AddCert(s.Certificate())
	return credentialhttp.WithRootCAs(pool)
}

func bearer(token string) credential.Lease {
	return credential.Lease{Type: credential.TypeBearer, Material: credential.Bearer([]byte(token)),
		Expiry: credential.Static()}
}

//nolint:revive // Test helpers take testing.T first for attribution.
func request(t *testing.T, ctx context.Context, method, target string, body io.Reader) *http.Request {
	t.Helper()
	r, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		t.Fatal("could not construct test request")
	}
	return r
}

func readResponse(resp *http.Response) (string, error) {
	p, err := io.ReadAll(resp.Body)
	closed := resp.Body.Close()
	if err != nil {
		return "", err
	}
	return string(p), closed
}

func await[T any](t *testing.T, ch <-chan T, event string) T {
	t.Helper()
	timer := time.NewTimer(watchdog)
	defer timer.Stop()
	select {
	case v := <-ch:
		return v
	case <-timer.C:
		t.Fatalf("timed out waiting for %s", event)
		var zero T
		return zero
	}
}

// Every client worker gets a deadline, its own result slot, and an unconditional
// join on the test goroutine (including when an assertion fails early).
func worker[T any](t *testing.T, event string, f func(context.Context) T) <-chan T {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), watchdog)
	result := make(chan T, 1)
	done := make(chan struct{})
	go func() { defer close(done); result <- f(ctx) }()
	t.Cleanup(func() { cancel(); await(t, done, event+" worker exit") })
	return result
}

func call(method string, revision uint64) credentialtest.Call {
	return credentialtest.Call{Method: method, Slot: "api", Revision: revision}
}

func wantCalls(t *testing.T, h *credentialtest.Harness, offset int, want ...credentialtest.Call) {
	t.Helper()
	got := h.Calls()[offset:]
	if !slices.Equal(got, want) {
		t.Fatalf("unexpected HTTP source call sequence (got %d calls, want %d)", len(got), len(want))
	}
}

type countedBody struct {
	io.Reader
	count  atomic.Int32
	closed chan struct{}
}

func newBody(r io.Reader) *countedBody { return &countedBody{Reader: r, closed: make(chan struct{})} }

func (b *countedBody) Close() error {
	if b.count.Add(1) == 1 {
		close(b.closed)
	}
	return nil
}
