package credentialhttp_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialhttp"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialtest"
)

type replayCase struct {
	name, method         string
	first, last          int
	body, rewind, broken bool
	opt403, report       bool
}

func TestHTTPReplayPolicy(t *testing.T) {
	h := mount(t)
	for _, tc := range []replayCase{
		{name: "bodyless", method: "GET", first: 401, last: 200, report: true},
		{name: "head", method: "HEAD", first: 401, last: 200, report: true},
		{name: "replace-upload", method: "PUT", first: 401, last: 200, body: true, rewind: true, report: true},
		{name: "single-use-upload", method: "DELETE", first: 401, body: true, report: true},
		{name: "key-is-not-idempotence", method: "POST", first: 401, body: true, rewind: true, report: true},
		{name: "patch-with-key", method: "PATCH", first: 401, report: true},
		{name: "report-last-attempt", method: "OPTIONS", first: 401, last: 401, report: true},
		{name: "forbidden-is-not-rejection", method: "GET", first: 403},
		{name: "explicit-forbidden", method: "GET", first: 403, last: 200, opt403: true, report: true},
		{name: "last-forbidden", method: "DELETE", first: 401, last: 403, opt403: true, report: true},
		{name: "proxy-rejection-is-not-origin", method: "GET", first: 407},
		{name: "factory-failure-preserves-response", method: "PUT", first: 401,
			body: true, rewind: true, broken: true, report: true},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.run(t, h) })
	}
}

func (tc replayCase) run(t *testing.T, h *credentialtest.Harness) {
	t.Helper()
	var hits atomic.Int32
	s := httptest.NewTLSServer(tc.target(&hits))
	t.Cleanup(s.Close)
	opts := []credentialhttp.Option{trust(s)}
	if tc.opt403 {
		opts = append(opts, credentialhttp.WithForbiddenRejection())
	}
	leases := []credential.Lease{bearer("first"), bearer("second")}
	tr := start(t, h, s.URL, credentialhttp.NewBearerTransport, leases, opts...)
	offset := len(h.Calls())
	r := request(t, bounded(t), tc.method, s.URL, nil)
	r.Header.Set("Idempotency-Key", "request-key")
	var bodies replayBodies
	bodies.attach(r, tc)
	resp, err := tr.RoundTrip(r)
	if err != nil {
		t.Fatal("unexpected policy failure")
	}
	content, err := readResponse(resp)
	expectedStatus, attempts := tc.first, 1
	if tc.last != 0 {
		expectedStatus, attempts = tc.last, 2
	}
	expectedContent := "response number " + strconv.Itoa(attempts)
	if tc.method == http.MethodHead {
		expectedContent = ""
	}
	if err != nil || resp.StatusCode != expectedStatus || content != expectedContent ||
		resp.Header.Get("X-Result") != "unchanged" || hits.Load() != int32(attempts) || resp.Request != r {
		t.Fatal("incorrect target response, credential revision, body or network attempt count")
	}
	bodies.assertClosed(t, r, tc.body && (tc.last != 0 || tc.broken))
	wantCalls(t, h, offset, tc.events()...)
}

func (tc replayCase) target(hits *atomic.Int32) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		auth, code := "Bearer first", tc.first
		if n == 2 && tc.last != 0 {
			auth, code = "Bearer second", tc.last
		} else if n != 1 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		p, err := io.ReadAll(r.Body)
		if err != nil || r.Header.Get("Authorization") != auth || r.Method != tc.method ||
			tc.body && string(p) != "upload" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("X-Result", "unchanged")
		w.WriteHeader(code)
		_, _ = io.WriteString(w, "response number "+strconv.Itoa(int(n)))
	})
}

func (tc replayCase) events() []credentialtest.Call {
	events := []credentialtest.Call{call("Get", 1)}
	if tc.report {
		events = append(events, call("Invalidate", 1))
	}
	if tc.last != 0 || tc.broken {
		events = append(events, call("Get", 2))
	}
	if tc.last == http.StatusUnauthorized || tc.last == http.StatusForbidden && tc.opt403 {
		events = append(events, call("Invalidate", 2))
	}
	return events
}

type replayBodies struct {
	sent, fresh *countedBody
	rewinds     int
}

func (b *replayBodies) attach(r *http.Request, tc replayCase) {
	if tc.body {
		b.sent = newBody(strings.NewReader("upload"))
		r.Body, r.ContentLength = b.sent, int64(len("upload"))
	}
	if tc.rewind {
		r.GetBody = func() (io.ReadCloser, error) {
			b.rewinds++
			b.fresh = newBody(strings.NewReader("upload"))
			if tc.broken {
				return b.fresh, errors.New("private upload factory failure")
			}
			return b.fresh, nil
		}
	}
}

func (b *replayBodies) assertClosed(t *testing.T, r *http.Request, fresh bool) {
	t.Helper()
	if b.sent != nil {
		await(t, b.sent.closed, "original upload close")
		if b.sent.count.Load() != 1 || r.Body != b.sent {
			t.Fatal("transport replaced or closed original upload twice")
		}
	}
	if !fresh {
		if b.rewinds != 0 {
			t.Fatal("unsafe replay borrowed a body")
		}
		return
	}
	if b.rewinds != 1 || b.fresh == nil {
		t.Fatal("retry did not acquire exactly one fresh upload")
	}
	await(t, b.fresh.closed, "replay upload close")
	if b.fresh.count.Load() != 1 {
		t.Fatal("replay body was not closed exactly once")
	}
}

func staleTarget(t *testing.T, arrived chan<- struct{}, leader, others <-chan struct{}) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer revision-one":
			select {
			case arrived <- struct{}{}:
			default:
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			gate := others
			if r.URL.Path == "/0" {
				gate = leader
			}
			if waitServer(t, gate, "stale-rejection test gate") {
				w.WriteHeader(http.StatusUnauthorized)
			}
		case "Bearer revision-two":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	})
}

func TestConcurrentStaleRejectionsDoNotRotateReplacement(t *testing.T) {
	const clients = 10
	h := mount(t)
	arrived := make(chan struct{}, clients)
	leader, others := make(chan struct{}), make(chan struct{})
	s := httptest.NewTLSServer(staleTarget(t, arrived, leader, others))
	t.Cleanup(s.Close)
	tr := start(t, h, s.URL, credentialhttp.NewBearerTransport,
		[]credential.Lease{bearer("revision-one"), bearer("revision-two"), bearer("not-yet-eligible")}, trust(s))
	var results [clients]<-chan bool
	for i := range results {
		r := request(t, t.Context(), http.MethodGet, s.URL+"/"+strconv.Itoa(i), nil)
		results[i] = worker(t, "concurrent GET", func(ctx context.Context) bool {
			resp, err := tr.RoundTrip(r.WithContext(ctx))
			if err != nil {
				return false
			}
			return resp.Body.Close() == nil && resp.StatusCode == http.StatusNoContent
		})
	}
	for range clients {
		await(t, arrived, "request authenticated with revision one")
	}
	close(leader)
	if !await(t, results[0], "first successful rotated request") {
		t.Fatal("leader did not use the replacement")
	}
	close(others) // All remaining rejections now demonstrably name a stale lease.
	for _, ch := range results[1:] {
		if !await(t, ch, "successful stale-rejection retry") {
			t.Fatal("stale rejection rotated or mixed the current credential")
		}
	}
	// The merged credential/source_integration_test.go holds an Invalidate
	// RPC open, deterministically proving overlap shares that one host RPC.
	// Here the leader already finished; delayed genuine reports must still
	// reach the host, without causing another rotation.
	reports := h.Count(call("Invalidate", 1))
	if reports < 2 || reports > clients || h.Count(call("Get", 1)) != clients || h.Count(call("Get", 2)) != clients ||
		h.Count(call("Invalidate", 2)) != 0 || len(h.Calls()) != 2*clients+reports {
		t.Fatal("concurrent requests did not use independent Gets and exactly one host rotation")
	}
}

func TestStalledRejectionBodyCannotHoldRetry(t *testing.T) {
	h := mount(t)
	closed := make(chan struct{})
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer first" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, "partial")
			_ = http.NewResponseController(w).Flush()
			waitServer(t, r.Context().Done(), "drain cancellation at stalled peer")
			close(closed)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(s.Close)
	leases := []credential.Lease{bearer("first"), bearer("second")}
	tr := start(t, h, s.URL, credentialhttp.NewBearerTransport, leases, trust(s))
	r := request(t, bounded(t), http.MethodGet, s.URL, nil)
	resp, err := tr.RoundTrip(r)
	if err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatal("a stalled rejection prevented the authorized retry")
	}
	_ = resp.Body.Close()
	await(t, closed, "rejected connection closing before the peer finishes its body")
	wantCalls(t, h, 0, call("Get", 1), call("Invalidate", 1), call("Get", 2))
}

func TestUnavailableReplacementReturnsTypedGetFailure(t *testing.T) {
	h := mount(t)
	s := httptest.NewTLSServer(h.Target(http.StatusUnauthorized))
	t.Cleanup(s.Close)
	tr := start(t, h, s.URL, credentialhttp.NewBearerTransport, []credential.Lease{bearer("only")}, trust(s))
	r := request(t, bounded(t), http.MethodGet, s.URL, nil)
	resp, err := (&http.Client{Transport: tr}).Do(r)
	var f *credential.FailureError
	if resp != nil || !errors.Is(err, credential.ErrInteractionRequired) || !errors.As(err, &f) || f.Slot != "api" {
		t.Fatal("replacement Get did not preserve its actionable slot failure")
	}
	wantCalls(t, h, 0, call("Get", 1), credentialtest.Call{Method: "Target"}, call("Invalidate", 1), call("Get", 2))
}

func TestNetworkFailureNeverReplaysKeyedRequestOrInvalidates(t *testing.T) {
	h := mount(t)
	var posts atomic.Int32
	ended := make(chan struct{}, 2) // Also join a bad implicit replay on failure.
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		posts.Add(1)
		defer func() { ended <- struct{}{} }()
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error("could not interrupt test connection")
			return
		}
		_ = conn.Close() // No HTTP rejection, even though the peer received the request.
	}))
	t.Cleanup(func() {
		s.Close()
		for range posts.Load() {
			await(t, ended, "interrupted target handler exit")
		}
	})
	tr := start(t, h, s.URL, credentialhttp.NewBearerTransport, []credential.Lease{bearer("one")}, trust(s))
	ctx := bounded(t)
	warm, warmErr := tr.RoundTrip(request(t, ctx, http.MethodGet, s.URL, nil))
	if warmErr != nil {
		t.Fatal("could not prime a previously successful exchange")
	}
	_ = warm.Body.Close()
	r := request(t, ctx, http.MethodPost, s.URL, nil)
	r.Header.Set("Idempotency-Key", "caller-assertion")
	if resp, err := tr.RoundTrip(r); resp != nil || !errors.Is(err, credentialhttp.ErrExchange) || posts.Load() != 1 {
		t.Fatal("network failure caused implicit replay or exposed native failure")
	}
	wantCalls(t, h, 0, call("Get", 1), call("Get", 1))
}
