package credentialhttp_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialhttp"
)

// Server handlers cannot FailNow. A broken adapter must not hang server
// shutdown, even if it never propagates the cancellation being tested.
func waitServer(t *testing.T, ch <-chan struct{}, event string) bool {
	t.Helper()
	timer := time.NewTimer(watchdog)
	defer timer.Stop()
	select {
	case <-ch:
		return true
	case <-timer.C:
		t.Errorf("timed out waiting for %s", event)
		return false
	}
}

func TestHTTPFiniteLeaseExpiresDuringTLSHandshake(t *testing.T) {
	h := mount(t)
	var served atomic.Int32
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		served.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	entered, resume := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(resume) })
	s.TLS = &tls.Config{MinVersion: tls.VersionTLS12}
	s.TLS.GetConfigForClient = func(_ *tls.ClientHelloInfo) (*tls.Config, error) {
		close(entered)
		if !waitServer(t, resume, "test to release TLS handshake") {
			return nil, errors.New("handshake gate expired")
		}
		return nil, nil //nolint:nilnil // TLS requires nil to keep the server's selected configuration.
	}
	s.StartTLS()
	t.Cleanup(s.Close)
	t.Cleanup(unblock)
	l := bearer("expiring")
	l.Expiry = credential.Until(h.Now().Add(30 * time.Second))
	tr := start(t, h, s.URL, credentialhttp.NewBearerTransport, []credential.Lease{l}, trust(s))
	r := request(t, t.Context(), http.MethodGet, s.URL, nil)
	finished := worker(t, "delayed handshake", func(ctx context.Context) error {
		resp, err := tr.RoundTrip(r.WithContext(ctx))
		if resp != nil {
			_ = resp.Body.Close()
		}
		return err
	})
	await(t, entered, "verified dial after initial Get")
	h.Advance(30 * time.Second)
	unblock()
	err := await(t, finished, "withholding expired lease")
	if !errors.Is(err, credential.ErrLeaseExpired) || served.Load() != 0 {
		t.Fatal("material passed its finite SDK-clock expiry during the TLS handshake")
	}
	wantCalls(t, h, 0, call("Get", 1))
}

func TestHTTPInterruptionDuringRetry(t *testing.T) {
	h := mount(t)
	entered, stopped := make(chan struct{}), make(chan struct{})
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer one":
			w.WriteHeader(http.StatusUnauthorized)
		case "Bearer two":
			close(entered)
			waitServer(t, r.Context().Done(), "retry canceled at admitted target")
			close(stopped)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(s.Close)
	tr := start(t, h, s.URL, credentialhttp.NewBearerTransport, []credential.Lease{bearer("one"), bearer("two")}, trust(s))
	ctx, cancel := context.WithCancelCause(bounded(t))
	defer cancel(nil)
	r := request(t, ctx, http.MethodGet, s.URL, nil)
	done := worker(t, "second network attempt", func(context.Context) error {
		resp, err := tr.RoundTrip(r)
		if resp != nil {
			_ = resp.Body.Close()
		}
		return err
	})
	await(t, entered, "retry with new authorization")
	cancel(errors.New("private caller cancellation cause"))
	err := await(t, done, "interrupted second attempt")
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "private") {
		t.Fatal("retry did not preserve safe cancellation")
	}
	await(t, stopped, "canceled retry handler exit")
	wantCalls(t, h, 0, call("Get", 1), call("Invalidate", 1), call("Get", 2))
}

func TestCancelWhileRecreatingBodyClosesAbandonedCopy(t *testing.T) {
	h := mount(t)
	s := httptest.NewTLSServer(h.Target(401))
	t.Cleanup(s.Close)
	tr := start(t, h, s.URL, credentialhttp.NewBearerTransport, []credential.Lease{bearer("one"), bearer("two")}, trust(s))
	ctx, cancel := context.WithCancel(bounded(t))
	defer cancel()
	r := request(t, ctx, http.MethodPut, s.URL, strings.NewReader("upload"))
	unread := strings.NewReader("upload")
	fresh := newBody(unread)
	r.GetBody = func() (io.ReadCloser, error) { cancel(); return fresh, nil }
	resp, err := tr.RoundTrip(r)
	if resp != nil || !errors.Is(err, context.Canceled) || fresh.count.Load() != 1 ||
		unread.Len() != len("upload") || h.Count(call("Get", 2)) != 1 {
		t.Fatal("canceled rewind was sent, leaked, or not closed exactly once")
	}
}

func TestHTTPRemoveDuringResponseStream(t *testing.T) {
	h := mount(t)
	stopped := make(chan struct{})
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "x")
		_ = http.NewResponseController(w).Flush()
		waitServer(t, r.Context().Done(), "source removal on response stream")
		close(stopped)
	}))
	t.Cleanup(s.Close)
	tr := start(t, h, s.URL, credentialhttp.NewBearerTransport, []credential.Lease{bearer("one")}, trust(s))
	r := request(t, bounded(t), http.MethodGet, s.URL, nil)
	resp, err := tr.RoundTrip(r)
	if err != nil {
		t.Fatal("could not start response stream")
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	var first [1]byte
	if _, err = io.ReadFull(resp.Body, first[:]); err != nil || first[0] != 'x' {
		t.Fatal("missing first byte of live response")
	}
	if err = h.Remove(bounded(t)); err != nil {
		t.Fatal("could not remove generation")
	}
	// Retirement ends the stream: its next read reports it and the server sees the connection go. A read
	// which is already blocked when retirement arrives is covered, from inside a controlled underlying
	// read, by TestRetirementInterruptsABlockedBodyRead.
	if _, err = resp.Body.Read(first[:]); !errors.Is(err, credential.ErrSourceRetired) {
		t.Fatal("a body read after retirement did not return the source retirement class")
	}
	await(t, stopped, "retired streaming connection close")
	before := len(h.Calls())
	late, err := tr.RoundTrip(r)
	if late != nil || !errors.Is(err, credential.ErrSourceRetired) || len(h.Calls()) != before {
		t.Fatal("retired generation reused its source or opened a new request")
	}
}

// net/http reports nil from Close once a body was read to its end. The real
// source must not turn a later caller cancellation or source retirement into a
// Close failure; a body which was not read through still reports its fence.
func TestHTTPCloseAfterCompleteReadIgnoresLaterCancellationAndRetirement(t *testing.T) {
	h := mount(t)
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "complete")
	}))
	t.Cleanup(s.Close)
	tr := start(t, h, s.URL, credentialhttp.NewBearerTransport, []credential.Lease{bearer("one")}, trust(s))
	ctx, cancel := context.WithCancel(bounded(t))
	defer cancel()
	resp, err := tr.RoundTrip(request(t, ctx, http.MethodGet, s.URL, nil))
	if err != nil {
		t.Fatal("request failed")
	}
	if p, readErr := io.ReadAll(resp.Body); readErr != nil || string(p) != "complete" {
		t.Fatal("could not read the complete body")
	}
	cancel()
	if err = resp.Body.Close(); err != nil {
		t.Fatal("cancellation after a complete read turned Close into a failure")
	}
	resp, err = tr.RoundTrip(request(t, bounded(t), http.MethodGet, s.URL, nil))
	if err != nil {
		t.Fatal("second request failed")
	}
	if p, readErr := io.ReadAll(resp.Body); readErr != nil || string(p) != "complete" {
		t.Fatal("could not read the second complete body")
	}
	if err = h.Remove(bounded(t)); err != nil {
		t.Fatal("could not retire the generation")
	}
	if err = resp.Body.Close(); err != nil {
		t.Fatal("retirement after a complete read turned Close into a failure")
	}
}

type blockedUpload struct {
	entered, closed chan struct{}
	started, ended  sync.Once
	count           atomic.Int32
}

func (b *blockedUpload) Read(_ []byte) (int, error) {
	b.started.Do(func() { close(b.entered) })
	timer := time.NewTimer(watchdog)
	defer timer.Stop()
	select {
	case <-b.closed:
		return 0, errors.New("private upload shutdown")
	case <-timer.C:
		return 0, errors.New("test upload was never closed")
	}
}

func (b *blockedUpload) Close() error {
	b.count.Add(1)
	b.ended.Do(func() { close(b.closed) })
	return nil
}

func TestCancelInterruptsBlockedRequestBodyRead(t *testing.T) {
	h := mount(t)
	s := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
	}))
	t.Cleanup(s.Close)
	tr := start(t, h, s.URL, credentialhttp.NewBearerTransport, []credential.Lease{bearer("one")}, trust(s))
	ctx, cancel := context.WithCancel(bounded(t))
	defer cancel()
	b := &blockedUpload{entered: make(chan struct{}), closed: make(chan struct{})}
	r := request(t, ctx, http.MethodPut, s.URL, b)
	done := worker(t, "blocked upload", func(context.Context) error {
		resp, err := tr.RoundTrip(r)
		if resp != nil {
			_ = resp.Body.Close()
		}
		return err
	})
	await(t, b.entered, "blocked request body read")
	cancel()
	await(t, b.closed, "cancellation to close blocked upload")
	if err := await(t, done, "upload writer exit"); !errors.Is(err, context.Canceled) || b.count.Load() != 1 {
		t.Fatal("caller cancellation leaked the upload writer or closed its body twice")
	}
	wantCalls(t, h, 0, call("Get", 1))
}

// Count only goroutines born in this exchange. An absolute process count also
// includes unrelated gRPC/OS activity. Never put a URL or a lease in a label.
func exchangeGoroutines(t *testing.T, marker string) int {
	t.Helper()
	var profile bytes.Buffer
	if err := pprof.Lookup("goroutine").WriteTo(&profile, 1); err != nil {
		t.Fatal("could not count HTTP goroutines")
	}
	count, weight := 0, 0
	for line := range strings.SplitSeq(profile.String(), "\n") {
		if n, _, ok := strings.Cut(line, " @ "); ok {
			weight, _ = strconv.Atoi(n)
		}
		if strings.HasPrefix(line, "# labels:") && strings.Contains(line, marker) {
			count += weight
		}
	}
	return count
}

func TestRetirementReleasesHTTPConnectionsAndWorkers(t *testing.T) {
	h := mount(t)
	var opened, closed atomic.Int32
	stop, arrived, connClosed := make(chan struct{}), make(chan struct{}), make(chan struct{}, 1)
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(arrived)
		waitServer(t, r.Context().Done(), "retired network request cancellation")
		close(stop)
	}))
	s.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			opened.Add(1)
		}
		if state == http.StateClosed {
			closed.Add(1)
			select {
			case connClosed <- struct{}{}:
			default:
			}
		}
	}
	s.StartTLS()
	t.Cleanup(s.Close)
	tr := start(t, h, s.URL, credentialhttp.NewBearerTransport, []credential.Lease{bearer("one")}, trust(s))
	const marker = "credentialhttp-retirement-check"
	if exchangeGoroutines(t, marker) != 0 {
		t.Fatal("unexpected labeled HTTP workers before dispatch")
	}
	r := request(t, t.Context(), http.MethodGet, s.URL, nil)
	done := worker(t, "active exchange", func(ctx context.Context) error {
		var err error
		pprof.Do(ctx, pprof.Labels("exchange", marker), func(labeled context.Context) {
			var resp *http.Response
			resp, err = tr.RoundTrip(r.WithContext(labeled))
			if resp != nil {
				_ = resp.Body.Close()
			}
		})
		return err
	})
	await(t, arrived, "active authenticated exchange")
	if exchangeGoroutines(t, marker) == 0 || opened.Load() != 1 {
		t.Fatal("missing positive control for active HTTP workers and connection")
	}
	if err := h.Remove(bounded(t)); err != nil {
		t.Fatal("could not retire active generation")
	}
	if err := await(t, done, "retired RoundTrip"); !errors.Is(err, credential.ErrSourceRetired) {
		t.Fatal("retired request lost its typed source failure")
	}
	await(t, stop, "retired handler exit")
	await(t, connClosed, "retired HTTP connection close")
	if opened.Load() != closed.Load() {
		t.Fatal("retirement left an HTTP connection open")
	}
	h.Retire() // Also join the mounted pair before checking for leaked work.
	timer := time.NewTimer(watchdog)
	defer timer.Stop()
	for exchangeGoroutines(t, marker) != 0 {
		select {
		case <-timer.C:
			t.Fatal("timed out waiting for retired HTTP goroutines to exit")
		default:
			runtime.Gosched()
		}
	}
}

func TestBindLossInterruptsActiveHTTPWithSourceFailure(t *testing.T) {
	h := mount(t)
	entered := make(chan struct{})
	s := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(entered)
		waitServer(t, r.Context().Done(), "bind retirement reaching the target")
	}))
	t.Cleanup(s.Close)
	var source credential.Source
	captureSource := func(
		src credential.Source, origin string, opts ...credentialhttp.Option,
	) (*credentialhttp.Transport, error) {
		source = src
		return credentialhttp.NewBearerTransport(src, origin, opts...)
	}
	tr := start(t, h, s.URL, captureSource, []credential.Lease{bearer("one")}, trust(s))
	r := request(t, t.Context(), http.MethodGet, s.URL, nil)
	expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Minute))
	defer cancel()
	expiredResp, expiredErr := tr.RoundTrip(r.WithContext(expired))
	if expiredResp != nil || !errors.Is(expiredErr, context.DeadlineExceeded) || len(h.Calls()) != 0 {
		t.Fatal("expired caller deadline admitted a Get or lost its class")
	}
	done := worker(t, "bind retirement", func(ctx context.Context) error {
		resp, err := tr.RoundTrip(r.WithContext(ctx))
		if resp != nil {
			_ = resp.Body.Close()
		}
		return err
	})
	await(t, entered, "authenticated request on live bind")
	h.Retire()
	_, want := source.Get(bounded(t))
	got := await(t, done, "HTTP interruption after bind loss")
	if want == nil || errors.Is(want, context.Canceled) || !errors.Is(got, want) {
		t.Fatal("HTTP did not preserve the real source's permanent bind failure")
	}
}
