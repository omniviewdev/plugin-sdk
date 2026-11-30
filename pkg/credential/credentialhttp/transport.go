// Package credentialhttp authenticates requests to one explicit HTTPS origin
// using a live SDK credential source. The host, not the transport, owns refresh.
// A plugin module outside this SDK must also select the SDK's gRPC fork with a
// replace directive, which Go does not inherit; see docs/resource-v2-api.md,
// "Source-session transport".
package credentialhttp

import (
	"context"
	"crypto/x509"
	"io"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/internal/httplifetime"
)

// Error classifies local HTTP policy and exchange failures without retaining
// inputs, peer text or native errors. Source failures keep their SDK types.
// http.Client can wrap these in a *url.Error containing the caller's URL.
// Do not log that outer string; inspect its Err or use errors.Is/As.
type Error uint8

const (
	// ErrOrigin refuses an invalid origin or a request outside its authority.
	ErrOrigin Error = iota + 1
	// ErrInvalidRequest refuses unsupported or ambiguous request framing.
	ErrInvalidRequest
	// ErrHeaderConflict refuses an existing authentication or Host header.
	ErrHeaderConflict
	// ErrConfiguration refuses an invalid option or a source without SDK lifetime.
	ErrConfiguration
	// ErrExchange reports a network, TLS or body failure without its native text.
	ErrExchange
)

func (e Error) Error() string {
	switch e {
	case ErrOrigin:
		return "credential HTTP origin refused"
	case ErrInvalidRequest:
		return "credential HTTP request refused"
	case ErrHeaderConflict:
		return "credential HTTP header conflict"
	case ErrConfiguration:
		return "invalid credential HTTP configuration"
	case ErrExchange:
		return "credential HTTP exchange failed"
	default:
		return "invalid credential HTTP error"
	}
}

// Option selects a closed transport policy. Supply each option at most once.
type Option struct {
	roots     *x509.CertPool
	forbidden bool
}

// WithRootCAs replaces system roots with a snapshot of roots. It must be
// non-nil. As with crypto/x509, keep certificates in the pool immutable.
func WithRootCAs(roots *x509.CertPool) Option { return Option{roots: roots} }

// WithForbiddenRejection treats 403 as credential rejection in addition to
// 401. Use only if the admitted service uses 403 for invalid credentials,
// not merely for insufficient permission to perform an operation.
func WithForbiddenRejection() Option { return Option{forbidden: true} }

type liveSource interface {
	credential.Source
	HTTPRequestScope(context.Context) httplifetime.Scope
}

// Transport authenticates only at its exact origin. It owns its verified
// direct HTTP/1.1 transport, uses no proxy or caller httptrace hooks, and does
// not follow redirects. http.Client re-enters origin admission for each hop.
// Each attempt uses a fresh TLS connection. There is no automatic network
// replay, protocol upgrade, proxy, HTTP/2 frame logging or decompression.
// No connection is kept alive today, so CloseIdleConnections currently has
// nothing to release; call it from DestroyClient anyway.
// The configured origin is raw text. A request URL may have already lost
// its original escaping; the adapter validates its actual parsed authority.
// Only a source returned by credential.SourceFor works here, because only it
// carries the generation's lifetime. Any other Source, including a wrapper or
// a fake, is refused with ErrConfiguration; script a real source with the
// credentialtest harness instead. Keep the transport, not a lease, in the
// native client. Concurrent requests are safe. The zero value cannot send.
// Do not copy a Transport after first use.
type Transport struct {
	redacted
	source    liveSource
	authority string
	kind      string
	wire      *http.Transport
	forbidden bool
}

// NewBearerTransport uses only an exact core.bearer/v1 lease. The origin is
// https://host[:port] with an optional final /. The host is an ASCII DNS name
// (IDNs already supplied as A-labels, whose last label is not all digits or
// hexadecimal), a dotted-decimal IPv4 address, or a bracketed IPv6 literal
// spelled as requests will spell it: no zone or IPv4-mapped form, and only
// ASCII case may differ. No trailing dot.
// The source must be the one credential.SourceFor returned; see Transport.
func NewBearerTransport(source credential.Source, origin string, opts ...Option) (*Transport, error) {
	return newTransport(source, origin, credential.TypeBearer, opts)
}

// NewBasicTransport uses only an exact core.basic/v1 lease and RFC 7617 Basic
// authentication. It has the same source, origin, trust, and replay policy as bearer.
func NewBasicTransport(source credential.Source, origin string, opts ...Option) (*Transport, error) {
	return newTransport(source, origin, credential.TypeBasic, opts)
}

func newTransport(source credential.Source, origin, kind string, opts []Option) (*Transport, error) {
	authority, ok := parseOrigin(origin)
	if !ok {
		return nil, ErrOrigin
	}
	s, ok := source.(liveSource)
	if !ok {
		return nil, ErrConfiguration
	}
	t := &Transport{source: s, authority: authority, kind: kind}
	var roots *x509.CertPool
	for _, opt := range opts {
		switch {
		case opt.roots != nil && roots == nil:
			roots = opt.roots.Clone()
		case opt.forbidden && !t.forbidden:
			t.forbidden = true
		default:
			return nil, ErrConfiguration
		}
	}
	t.wire = newWire(roots)
	return t, nil
}

// CloseIdleConnections releases idle network resources without canceling
// requests. No connection is kept alive today, so there is currently nothing to
// release; later pooling would not change this call. Retirement of the source
// independently cancels active exchanges.
func (t *Transport) CloseIdleConnections() {
	if t != nil && t.wire != nil {
		t.wire.CloseIdleConnections()
	}
}

// RoundTrip authenticates and sends one request. A source Get precedes every
// send: one for the first attempt and, after an authenticated rejection of a
// retryable request, one more to learn whether a newer revision exists. Each
// authenticated 401 (also 403 if opted in) reports the sent receipt, even on
// the last attempt. Only GET, HEAD, OPTIONS, PUT and DELETE can retry, with a
// strictly newer revision and either no body or a fresh GetBody copy. A fresh
// lease of the same or an older revision is never sent; its Get still happened,
// and the original rejection is returned. Idempotency-Key is not permission.
// A rejection not retried remains readable; source errors are returned as
// errors. The returned Request never references the private Authorization.
// As with net/http, Close on an upload must unblock its Read. GetBody has
// no cancellation argument and must return promptly; an abandoned copy is
// closed. A panic in GetBody or an upload body on the calling goroutine propagates, but only after
// the lease is wiped, an unreturned response is closed and the request scope is released. That
// cleanup is guaranteed for panics on the calling goroutine only: a panic in an upload body's Read on
// net/http's own writer goroutine ends the process, exactly as it does with net/http alone.
// Treat the peer's response headers, status and body as untrusted.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t == nil || t.wire == nil {
		if req != nil {
			closeBody(req.Body)
		}
		return nil, ErrConfiguration
	}
	if err := t.admit(req); err != nil {
		if req != nil {
			closeBody(req.Body)
		}
		return nil, err
	}
	// Snapshot the admitted request before calling the source, GetBody or
	// an upload reader. None of them can change the next method or target.
	base := *req
	u := *req.URL
	u.Scheme, u.Host = "https", t.authority
	base.URL, base.Host = &u, t.authority
	base.Header = req.Header.Clone()
	if base.Header == nil {
		base.Header = make(http.Header, 1)
	}
	base.TransferEncoding = slices.Clone(req.TransferEncoding)
	base.Trailer, base.Response = nil, nil
	scope := t.source.HTTPRequestScope(req.Context())
	owned := false // A returned body takes over the scope; every other exit, including a panic, releases it.
	defer func() {
		if !owned {
			scope.Release()
		}
	}()
	flight, err := t.exchange(scope, &base)
	if err != nil {
		if fence := scope.Check(time.Time{}); fence != nil {
			return nil, fence
		}
		return nil, err
	}
	resp := flight.response
	resp.Request = req
	if resp.Body == http.NoBody {
		flight.cancel()
	} else {
		resp.Body = &responseBody{raw: resp.Body, scope: scope, cancel: flight.cancel}
		owned = true
	}
	if err = scope.Check(time.Time{}); err != nil {
		_ = resp.Body.Close()
		return nil, err
	}
	return resp, nil
}

func (t *Transport) exchange(scope httplifetime.Scope, req *http.Request) (flight, error) {
	lease, err := t.source.Get(scope.Context)
	if err != nil {
		closeBody(req.Body)
		return flight{}, err
	}
	// held is the rejected response this function owns until it returns it.
	// Every exit, including a panic in the caller's GetBody, wipes the lease
	// still in hand and abandons a response that was not returned. A panic is
	// never recovered here.
	var held flight
	defer func() {
		lease.Wipe()
		held.discard(false)
	}()
	body := req.Body
	for attempt := 0; ; attempt++ {
		held, err = t.send(scope, req, body, &lease, attempt != 0)
		rejected := err == nil && (held.response.StatusCode == http.StatusUnauthorized ||
			t.forbidden && held.response.StatusCode == http.StatusForbidden)
		revision := lease.Revision
		if rejected {
			err = t.source.Invalidate(scope.Context, lease, credential.TargetRejected)
		}
		lease.Wipe()
		if err != nil {
			return flight{}, err
		}
		if !rejected || attempt != 0 || !replayable(req) {
			return take(&held), nil
		}
		// Don't consume the rejection until we know we can actually retry.
		lease, err = t.source.Get(scope.Context)
		if err != nil {
			return flight{}, err
		}
		if err = scope.Check(time.Time{}); err != nil {
			return flight{}, err
		}
		var ok bool
		body, ok = replacementBody(req, revision, lease.Revision)
		if !ok {
			return take(&held), nil
		}
		if err = scope.Check(time.Time{}); err != nil {
			closeBody(body)
			return flight{}, err
		}
		take(&held).discard(true) // The rejected response is closed before the retry is sent.
	}
}

// take hands f to the caller and clears the owner's copy, so its cleanup no longer applies.
func take(f *flight) flight {
	out := *f
	*f = flight{}
	return out
}

func replayable(r *http.Request) bool {
	switch r.Method {
	case "", http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodPut, http.MethodDelete:
		return r.Body == nil || r.Body == http.NoBody || r.GetBody != nil
	default:
		return false
	}
}

func replacementBody(r *http.Request, sent, fresh uint64) (io.ReadCloser, bool) {
	if fresh <= sent {
		return nil, false
	}
	if r.Body == nil || r.Body == http.NoBody {
		return r.Body, true
	}
	body, err := r.GetBody()
	if err != nil || body == nil {
		closeBody(body)
		return nil, false
	}
	return body, true
}

func closeBody(body io.ReadCloser) {
	if body != nil {
		_ = body.Close()
	}
}

func (t *Transport) send(
	scope httplifetime.Scope, req *http.Request, body io.ReadCloser, lease *credential.Lease, retry bool,
) (flight, error) {
	expires, _ := lease.Expiry.ExpiresAt() // Only admitted source leases reach here.
	if err := scope.Check(expires); err != nil {
		closeBody(body)
		return flight{}, err
	}
	header, err := authorization(t.kind, *lease)
	// Get transferred these bytes. Only the receipt, never the material,
	// is needed to report rejection. Go cannot wipe immutable header strings.
	lease.Material.Wipe()
	if err != nil {
		closeBody(body)
		return flight{}, err
	}
	ctx, cancel := context.WithCancel(scope.Context)
	gate := &sendGate{ctx: ctx, check: scope.Check, expires: expires}
	// The wire request never carries GetBody or reaches the caller. On a
	// retry its predecessor can still be writing: replace our private map,
	// sharing only immutable header values. Never edit the preceding map.
	out := req.WithContext(context.WithValue(ctx, gateKey{}, gate))
	if retry {
		out.Header = maps.Clone(req.Header)
	}
	out.Header.Set("Authorization", header)
	out.Body, out.GetBody, out.Close = cancelableUpload(ctx, body), nil, true
	returned := false
	defer func() {
		if !returned { // A panic left neither the context nor the upload with an owner.
			cancel()
			closeBody(out.Body)
		}
	}()
	if err = scope.Check(expires); err != nil {
		return flight{}, err
	}
	resp, err := t.wire.RoundTrip(out) //nolint:bodyclose // flight transfers the body to RoundTrip or discard.
	returned = true
	if err != nil {
		cancel()
		if gate.expired.Load() {
			return flight{}, credential.ErrLeaseExpired
		}
		return flight{}, nativeError(err)
	}
	// Detach the private request without changing concurrently read headers.
	resp.Request = nil
	result := flight{response: resp, cancel: cancel}
	if resp.StatusCode == http.StatusSwitchingProtocols {
		result.discard(false)
		return flight{}, ErrInvalidRequest
	}
	return result, nil
}
