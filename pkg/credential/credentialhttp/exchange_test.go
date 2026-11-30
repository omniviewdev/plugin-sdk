package credentialhttp //nolint:testpackage // A fake satisfying the unexported source seam makes ownership observable.

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/internal/httplifetime"
)

// Only a hang guard: every verdict below comes from a named event or an exact
// byte comparison, never from elapsed time.
const exchangeWatchdog = 10 * time.Second

type handedOut struct {
	revision uint64
	token    []byte // The exact array the transport was given, so a later wipe is observable.
	handle   []byte
	want     string // The handle as acquired.
}

type invalidation struct {
	revision     uint64
	materialLen  int
	handleIntact bool
}

type arrayState struct {
	revision              uint64
	tokenZero, handleZero bool
}

// ownedSource satisfies the unexported liveSource seam. Like the SDK source it
// gives every Get independent caller-owned bytes, and it keeps the arrays it
// handed out so a test can see which of them the transport has wiped.
type ownedSource struct {
	script          []credential.Lease
	cancelOnRelease bool // The SDK scope cancels its context on release; some tests isolate other owners.
	retired         atomic.Bool
	scopes          atomic.Int32
	releases        atomic.Int32

	mu          sync.Mutex
	gets        int
	handed      []handedOut
	invalidated []invalidation
}

func fakeLease(revision uint64, token string) credential.Lease {
	return credential.Lease{Type: credential.TypeBearer, Material: credential.Bearer([]byte(token)),
		Handle: []byte("handle-" + token), Revision: revision, Expiry: credential.Static()}
}

func (s *ownedSource) Get(context.Context) (credential.Lease, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gets == len(s.script) {
		return credential.Lease{}, errors.New("fake source script exhausted")
	}
	l := s.script[s.gets]
	s.gets++
	token, _ := credential.ReadBearer(l.Material)
	l.Material, l.Handle = credential.Bearer(bytes.Clone(token)), bytes.Clone(l.Handle)
	given, _ := credential.ReadBearer(l.Material)
	s.handed = append(s.handed, handedOut{revision: l.Revision, token: given, handle: l.Handle, want: string(l.Handle)})
	return l, nil
}

func (s *ownedSource) Invalidate(_ context.Context, l credential.Lease, _ credential.RejectionReason) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	intact := slices.ContainsFunc(s.handed, func(h handedOut) bool { return h.want == string(l.Handle) })
	s.invalidated = append(s.invalidated,
		invalidation{revision: l.Revision, materialLen: len(l.Material), handleIntact: intact})
	return nil
}

func (*ownedSource) Watch(context.Context) (credential.ReplacementStream, error) {
	return nil, errors.New("this fake source has no replacements")
}

func (s *ownedSource) HTTPRequestScope(caller context.Context) httplifetime.Scope {
	s.scopes.Add(1)
	ctx, cancel := caller, context.CancelFunc(func() {})
	if s.cancelOnRelease {
		ctx, cancel = context.WithCancel(caller)
	}
	var once sync.Once
	return httplifetime.Scope{
		Context: ctx,
		Release: func() {
			once.Do(func() { s.releases.Add(1) })
			cancel()
		},
		Check: func(time.Time) error {
			if s.retired.Load() {
				return credential.ErrSourceRetired
			}
			return caller.Err()
		},
	}
}

func allZero(p []byte) bool {
	return !slices.ContainsFunc(p, func(b byte) bool { return b != 0 })
}

// arrays reports, in acquisition order, which handed-out arrays are fully wiped.
func (s *ownedSource) arrays() []arrayState {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]arrayState, len(s.handed))
	for i, h := range s.handed {
		out[i] = arrayState{revision: h.revision, tokenZero: allZero(h.token), handleZero: allZero(h.handle)}
	}
	return out
}

func (s *ownedSource) invalidations() []invalidation {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.invalidated)
}

func (s *ownedSource) getCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gets
}

func wantAllWiped(t *testing.T, s *ownedSource, revisions ...uint64) {
	t.Helper()
	want := make([]arrayState, len(revisions))
	for i, r := range revisions {
		want[i] = arrayState{revision: r, tokenZero: true, handleZero: true}
	}
	if got := s.arrays(); !reflect.DeepEqual(got, want) {
		t.Fatalf("lease bytes were not all wiped: got %+v, want %+v", got, want)
	}
	if scopes, releases := s.scopes.Load(), s.releases.Load(); scopes != releases {
		t.Fatalf("request scopes still live: %d created, %d released", scopes, releases)
	}
}

type exchangeTarget struct {
	*httptest.Server
	opened, closed atomic.Int32
}

func newExchangeTarget(t *testing.T, handler func(n int, w http.ResponseWriter, r *http.Request)) *exchangeTarget {
	t.Helper()
	var requests atomic.Int32
	target := &exchangeTarget{}
	target.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler(int(requests.Add(1)), w, r)
	}))
	target.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			target.opened.Add(1)
		}
		if state == http.StateClosed {
			target.closed.Add(1)
		}
	}
	target.StartTLS()
	t.Cleanup(target.Close)
	return target
}

func exchangeTransport(t *testing.T, s *exchangeTarget, src *ownedSource) *Transport {
	t.Helper()
	pool := x509.NewCertPool()
	pool.AddCert(s.Certificate())
	tr, err := newTransport(src, s.URL, credential.TypeBearer, []Option{WithRootCAs(pool)})
	if err != nil {
		t.Fatal("could not construct the exchange transport")
	}
	return tr
}

//nolint:revive // Test helpers take testing.T first for attribution.
func exchangeRequest(t *testing.T, ctx context.Context, method, target string, body io.Reader) *http.Request {
	t.Helper()
	r, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		t.Fatal("could not construct the exchange request")
	}
	return r
}

func awaitEvent(t *testing.T, ch <-chan struct{}, event string) {
	t.Helper()
	timer := time.NewTimer(exchangeWatchdog)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
		t.Fatalf("timed out waiting for %s", event)
	}
}

// Handlers cannot FailNow; report a missed event and let the handler return.
func serverEvent(t *testing.T, ch <-chan struct{}, event string) bool {
	t.Helper()
	timer := time.NewTimer(exchangeWatchdog)
	defer timer.Stop()
	select {
	case <-ch:
		return true
	case <-timer.C:
		t.Errorf("timed out waiting for %s", event)
		return false
	}
}

func readAndClose(t *testing.T, resp *http.Response) string {
	t.Helper()
	p, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal("could not read the response body")
	}
	if err = resp.Body.Close(); err != nil {
		t.Fatal("could not close a fully read response body")
	}
	return string(p)
}

func panicValue(f func()) any {
	var value any
	func() {
		defer func() { value = recover() }()
		f()
	}()
	return value
}

// closeCounter counts closes of an upload. net/http closes a request body when its writer
// finishes, which can be after RoundTrip already returned the response: wait on closed.
type closeCounter struct {
	io.Reader
	closes atomic.Int32
	closed chan struct{} // Closed by the first Close.
}

func newCloseCounter(r io.Reader) *closeCounter {
	return &closeCounter{Reader: r, closed: make(chan struct{})}
}

func (c *closeCounter) Close() error {
	if c.closes.Add(1) == 1 {
		close(c.closed)
	}
	return nil
}

// The material must be gone before any byte reaches the wire, not merely before
// RoundTrip returns, and Invalidate must receive only the receipt. The handle
// stays intact exactly as long as the response is unclassified.
func TestExchangeWipesMaterialBeforeSendAndHandlesAfterClassification(t *testing.T) {
	src := &ownedSource{cancelOnRelease: true,
		script: []credential.Lease{fakeLease(1, "one"), fakeLease(2, "two")}}
	type seen struct {
		auth   string
		arrays []arrayState
	}
	var mu sync.Mutex
	var atTarget []seen
	s := newExchangeTarget(t, func(n int, w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		atTarget = append(atTarget, seen{r.Header.Get("Authorization"), src.arrays()})
		mu.Unlock()
		if n == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	tr := exchangeTransport(t, s, src)
	resp, err := tr.RoundTrip(exchangeRequest(t, t.Context(), http.MethodGet, s.URL, nil))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatal("rotation did not complete")
	}
	_ = readAndClose(t, resp)
	mu.Lock()
	got := slices.Clone(atTarget)
	mu.Unlock()
	want := []seen{
		{"Bearer one", []arrayState{{1, true, false}}},
		{"Bearer two", []arrayState{{1, true, true}, {2, true, false}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("material or receipts were wiped at the wrong time (values omitted)")
	}
	if got := src.invalidations(); !reflect.DeepEqual(got, []invalidation{{revision: 1, handleIntact: true}}) {
		t.Fatalf("Invalidate did not receive exactly the acquired receipt without material: %+v", got)
	}
	wantAllWiped(t, src, 1, 2)
}

// eventLog records adapter-side events in the order the adapter performed them.
type eventLog struct {
	mu     sync.Mutex
	events []string
}

func (l *eventLog) add(event string) {
	l.mu.Lock()
	l.events = append(l.events, event)
	l.mu.Unlock()
}

func (l *eventLog) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

type loggedBody struct {
	io.Reader
	log *eventLog
}

func (b loggedBody) Close() error { b.log.add("close rejected response"); return nil }

// loggedWire stands in for the network: it logs when the adapter hands it a request and when the
// adapter closes the rejected response it returned, so the order is the adapter's own.
type loggedWire struct {
	log   *eventLog
	sends atomic.Int32
}

func (w *loggedWire) RoundTrip(*http.Request) (*http.Response, error) {
	if w.sends.Add(1) == 1 {
		w.log.add("send first attempt")
		return &http.Response{StatusCode: http.StatusUnauthorized, Header: make(http.Header),
			Body: loggedBody{strings.NewReader("rejected"), w.log}}, nil
	}
	w.log.add("send retry")
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: http.NoBody}, nil
}

// The rejected response is closed before the retry is sent. Both events are the adapter's own, so
// the order does not depend on when any peer or connection notices anything.
func TestRejectedResponseIsClosedBeforeTheRetryIsSent(t *testing.T) {
	src := &ownedSource{cancelOnRelease: true,
		script: []credential.Lease{fakeLease(1, "one"), fakeLease(2, "two")}}
	tr, err := newTransport(src, "https://api.test", credential.TypeBearer, nil)
	if err != nil {
		t.Fatal("could not construct the transport")
	}
	log := &eventLog{}
	tr.wire.RegisterProtocol("https", &loggedWire{log: log})
	resp, err := tr.RoundTrip(exchangeRequest(t, t.Context(), http.MethodGet, "https://api.test/", nil))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatal("rotation did not complete")
	}
	_ = readAndClose(t, resp)
	want := []string{"send first attempt", "close rejected response", "send retry"}
	if got := log.all(); !slices.Equal(got, want) {
		t.Fatalf("the adapter's event order was %q, want %q", got, want)
	}
	wantAllWiped(t, src, 1, 2)
}

// A fresh lease is sent only if it is strictly newer than the rejected one. The
// positive control proves the cases below are not just a transport that never
// retries; the same-revision case is also covered by the helper unit test.
func TestRetryNeedsAStrictlyNewerRevision(t *testing.T) {
	for _, tc := range []struct {
		name   string
		second uint64
		sent   bool
	}{
		{"same revision", 5, false},
		{"older revision", 4, false},
		{"newer revision", 6, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := &ownedSource{cancelOnRelease: true,
				script: []credential.Lease{fakeLease(5, "one"), fakeLease(tc.second, "two")}}
			var hits atomic.Int32
			s := newExchangeTarget(t, func(_ int, w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if r.Header.Get("Authorization") == "Bearer two" {
					w.WriteHeader(http.StatusOK)
					return
				}
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, "original rejection")
			})
			tr := exchangeTransport(t, s, src)
			upload := newCloseCounter(strings.NewReader("upload"))
			r := exchangeRequest(t, t.Context(), http.MethodPut, s.URL, upload)
			var rewinds atomic.Int32
			r.GetBody = func() (io.ReadCloser, error) {
				rewinds.Add(1)
				return io.NopCloser(strings.NewReader("upload")), nil
			}
			resp, err := tr.RoundTrip(r)
			if err != nil {
				t.Fatal("request failed")
			}
			status, body := resp.StatusCode, readAndClose(t, resp)
			wantStatus, wantBody, wantHits, wantRewinds := http.StatusUnauthorized, "original rejection", int32(1), int32(0)
			if tc.sent {
				wantStatus, wantBody, wantHits, wantRewinds = http.StatusOK, "", 2, 1
			}
			awaitEvent(t, upload.closed, "the original upload to be closed")
			if status != wantStatus || body != wantBody || hits.Load() != wantHits || rewinds.Load() != wantRewinds ||
				upload.closes.Load() != 1 || src.getCount() != 2 {
				t.Fatalf("status %d body %q hits %d rewinds %d gets %d", status, body, hits.Load(), rewinds.Load(), src.getCount())
			}
			if got := src.invalidations(); len(got) != 1 || got[0].revision != 5 || !got[0].handleIntact {
				t.Fatalf("the rejection was not reported exactly once for the sent receipt: %+v", got)
			}
			wantAllWiped(t, src, 5, tc.second)
		})
	}
}

type panickingWire struct {
	value any
	ctx   chan context.Context
	body  chan io.ReadCloser
}

func (p panickingWire) RoundTrip(r *http.Request) (*http.Response, error) {
	p.ctx <- r.Context()
	p.body <- r.Body
	panic(p.value)
}

// A panic from the caller's GetBody must not leave the fresh lease, the
// rejected response or the request scope behind, and must not be swallowed.
// The scope is deliberately not canceled on release here: only the transport
// itself can have closed the rejected response.
func TestPanicInGetBodyLeavesNothingBehind(t *testing.T) {
	src := &ownedSource{script: []credential.Lease{fakeLease(1, "one"), fakeLease(2, "two")}}
	gone := make(chan struct{})
	s := newExchangeTarget(t, func(_ int, w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // The server notices a departure only after the request is read.
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, "partial")
		_ = http.NewResponseController(w).Flush()
		serverEvent(t, r.Context().Done(), "the panicking exchange to abandon its rejected response")
		close(gone)
	})
	tr := exchangeTransport(t, s, src)
	const boom = "caller GetBody panic"
	upload := newCloseCounter(strings.NewReader("upload"))
	r := exchangeRequest(t, t.Context(), http.MethodPut, s.URL, upload)
	r.GetBody = func() (io.ReadCloser, error) { panic(boom) }
	if got := panicValue(func() { _, _ = tr.RoundTrip(r) }); got != boom {
		t.Fatalf("the transport swallowed or replaced the caller's panic: %v", got)
	}
	awaitEvent(t, gone, "the rejected connection to close")
	awaitEvent(t, upload.closed, "the original upload to be closed")
	if upload.closes.Load() != 1 {
		t.Fatal("the original upload was not closed exactly once")
	}
	wantAllWiped(t, src, 1, 2)
}

// The wire can only panic through an injected protocol here, but the same
// ownership must hold: no live context, open upload, unwiped receipt or scope.
func TestPanicInTheWireLeavesNothingBehind(t *testing.T) {
	src := &ownedSource{script: []credential.Lease{fakeLease(1, "one")}}
	tr, err := newTransport(src, "https://api.test", credential.TypeBearer, nil)
	if err != nil {
		t.Fatal("could not construct the transport")
	}
	const boom = "wire panic"
	wire := panickingWire{value: boom, ctx: make(chan context.Context, 1), body: make(chan io.ReadCloser, 1)}
	tr.wire.RegisterProtocol("https", wire)
	upload := newCloseCounter(strings.NewReader("upload"))
	r := exchangeRequest(t, t.Context(), http.MethodPut, "https://api.test/", upload)
	if got := panicValue(func() { _, _ = tr.RoundTrip(r) }); got != boom {
		t.Fatalf("the transport swallowed or replaced the wire's panic: %v", got)
	}
	sent := <-wire.ctx
	<-wire.body
	awaitEvent(t, upload.closed, "the abandoned upload to be closed")
	if sent.Err() == nil || upload.closes.Load() != 1 {
		t.Fatal("the abandoned send kept its context or upload open")
	}
	wantAllWiped(t, src, 1)
}

// After the peer's body was read to its clean end, nothing the caller or the
// source does later can turn Close into a failure net/http would not report.
// A body that was not read through still reports a fence on Close and on Read.
func TestCloseAfterCompleteReadIgnoresLaterFences(t *testing.T) {
	src := &ownedSource{cancelOnRelease: true, script: []credential.Lease{fakeLease(1, "one"), fakeLease(2, "two")}}
	s := newExchangeTarget(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "complete")
	})
	tr := exchangeTransport(t, s, src)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	resp, err := tr.RoundTrip(exchangeRequest(t, ctx, http.MethodGet, s.URL, nil))
	if err != nil {
		t.Fatal("first request failed")
	}
	if p, readErr := io.ReadAll(resp.Body); readErr != nil || string(p) != "complete" {
		t.Fatal("could not read the complete body")
	}
	cancel()
	src.retired.Store(true)
	if err = resp.Body.Close(); err != nil {
		t.Fatalf("Close after a complete read reported %v", err)
	}
	src.retired.Store(false)
	resp, err = tr.RoundTrip(exchangeRequest(t, t.Context(), http.MethodGet, s.URL, nil))
	if err != nil {
		t.Fatal("second request failed")
	}
	var first [1]byte
	if _, err = io.ReadFull(resp.Body, first[:]); err != nil {
		t.Fatal("could not read the first byte")
	}
	src.retired.Store(true)
	if _, err = resp.Body.Read(first[:]); !errors.Is(err, credential.ErrSourceRetired) {
		t.Fatalf("Read after a fence reported %v", err)
	}
	if err = resp.Body.Close(); !errors.Is(err, credential.ErrSourceRetired) {
		t.Fatalf("Close of an incompletely read body reported %v", err)
	}
}
