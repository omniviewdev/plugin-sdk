package credentialhttp_test

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialhttp"
)

const (
	allowedToken    = "text.+/~_-09=="
	allowedUsername = "δοκιμή"
	allowedPassword = "colon:allowed"
)

func authTarget(w http.ResponseWriter, r *http.Request) {
	authorized := false
	switch r.URL.Path {
	case "/bearer":
		authorized = r.Header.Get("Authorization") == "Bearer "+allowedToken
	case "/basic":
		u, p, ok := r.BasicAuth()
		authorized = ok && u == allowedUsername && p == allowedPassword
	}
	if !authorized || r.Header.Get("X-Caller") != "original" || r.URL.Query().Get("q") != "unchanged" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, "ok")
}

func TestHTTPAuthenticatesWithoutMutatingOrCaching(t *testing.T) {
	h := mount(t)
	s := httptest.NewTLSServer(http.HandlerFunc(authTarget))
	t.Cleanup(s.Close)
	for _, tc := range []struct {
		name string
		ctor constructor
		l    credential.Lease
	}{
		{"bearer", credentialhttp.NewBearerTransport, bearer(allowedToken)},
		{"basic", credentialhttp.NewBasicTransport, credential.Lease{Type: credential.TypeBasic,
			Material: credential.Basic([]byte(allowedUsername), []byte(allowedPassword)),
			Expiry:   credential.UnknownUntilRejected()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := start(t, h, s.URL, tc.ctor, []credential.Lease{tc.l}, trust(s))
			offset := len(h.Calls())
			r := request(t, bounded(t), http.MethodGet, s.URL+"/"+tc.name+"?q=unchanged", nil)
			r.Header.Set("X-Caller", "original")
			assertReusableRequest(t, tr, r)
			wantCalls(t, h, offset, call("Get", 1), call("Get", 1))
			m := tc.l.Material
			if tc.name == "bearer" && string(m["token"]) != allowedToken || tc.name == "basic" &&
				(string(m["username"]) != allowedUsername || string(m["password"]) != allowedPassword) {
				t.Fatal("HTTP cleanup changed host-owned material")
			}
		})
	}
}

func assertReusableRequest(t *testing.T, tr *credentialhttp.Transport, r *http.Request) {
	t.Helper()
	originalURL, originalHost := *r.URL, r.Host
	for range 2 {
		resp, err := tr.RoundTrip(r)
		if err != nil {
			t.Fatal("authenticated request failed")
		}
		body, err := readResponse(resp)
		if err != nil || body != "ok" || resp.StatusCode != http.StatusOK ||
			resp.TLS == nil || len(resp.TLS.VerifiedChains) == 0 {
			t.Fatal("verified target did not receive the expected credential and request")
		}
		if resp.Request != r || len(r.Header) != 1 || r.Header.Get("X-Caller") != "original" ||
			*r.URL != originalURL || r.Host != originalHost || r.Body != nil || r.GetBody != nil || r.Close {
			t.Fatal("caller request changed or response retained private request")
		}
	}
}

func TestHTTPRefusesBeforeGetOrIO(t *testing.T) {
	h := mount(t)
	var connections atomic.Int32
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	s.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	s.StartTLS()
	t.Cleanup(s.Close)
	tr := start(t, h, s.URL, credentialhttp.NewBearerTransport, []credential.Lease{bearer("live")}, trust(s))
	before := len(h.Calls())
	for _, tc := range []struct {
		change func(*http.Request)
		want   error
	}{
		{func(r *http.Request) { r.URL.Scheme = "http" }, credentialhttp.ErrOrigin},
		{func(r *http.Request) { r.Host = "other.example" }, credentialhttp.ErrOrigin},
		{func(r *http.Request) { r.URL.User = url.User("user") }, credentialhttp.ErrOrigin},
		{func(r *http.Request) { r.URL.Opaque = "//other.example" }, credentialhttp.ErrOrigin},
		{func(r *http.Request) { r.Method = http.MethodTrace }, credentialhttp.ErrInvalidRequest},
		{func(r *http.Request) { r.Method = http.MethodConnect }, credentialhttp.ErrInvalidRequest},
		{func(r *http.Request) { r.Header["aUThorization"] = []string{"caller-private"} }, credentialhttp.ErrHeaderConflict},
		{func(r *http.Request) { r.Header["hOst"] = nil }, credentialhttp.ErrHeaderConflict},
	} {
		unread := strings.NewReader("untouched")
		body := newBody(unread)
		r := request(t, bounded(t), http.MethodGet, s.URL+"/?q=private", body)
		tc.change(r)
		if resp, err := tr.RoundTrip(r); resp != nil || !errors.Is(err, tc.want) {
			t.Fatal("unsafe request did not return its typed admission failure")
		}
		if body.count.Load() != 1 || unread.Len() != len("untouched") {
			t.Fatal("admission refusal must close, but not read, the input body")
		}
	}
	if len(h.Calls()) != before || connections.Load() != 0 {
		t.Fatal("policy refusal acquired a lease or opened a socket")
	}
	if err := h.Withdraw("api"); err != nil {
		t.Fatal("could not withdraw current lease")
	}
	r := request(t, bounded(t), http.MethodGet, s.URL+"/?q=private", nil)
	resp, err := (&http.Client{Transport: tr}).Do(r)
	var ue *url.Error
	var failure *credential.FailureError
	if resp != nil || !errors.As(err, &ue) || !errors.As(err, &failure) || failure.Slot != "api" ||
		!errors.Is(err, credential.ErrCredentialRequired) || connections.Load() != 0 ||
		strings.Contains(ue.Err.Error(), "private") {
		t.Fatal("Get failure lost its typed source reason or escaped the adapter boundary")
	}
}

func TestHTTPRejectsWrongTypeAndUntrustedTLS(t *testing.T) {
	h := mount(t)
	var served atomic.Int32
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		served.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(s.Close)
	wrong := credential.Lease{Type: credential.TypeOAuthTokenSet, Expiry: credential.Static(),
		Material: credential.OAuthTokenSet([]byte("access"), nil, []byte("Bearer"))}
	tr := start(t, h, s.URL, credentialhttp.NewBearerTransport, []credential.Lease{wrong}, trust(s))
	r := request(t, bounded(t), http.MethodGet, s.URL, nil)
	if resp, err := tr.RoundTrip(r); resp != nil || !errors.Is(err, credential.ErrInvalidMaterial) {
		t.Fatal("OAuth token set must not project to bearer implicitly")
	}
	pool := x509.NewCertPool()
	tr = start(t, h, s.URL, credentialhttp.NewBearerTransport,
		[]credential.Lease{bearer("live")}, credentialhttp.WithRootCAs(pool))
	pool.AddCert(s.Certificate()) // Must not change the constructed transport's trust.
	offset := len(h.Calls())
	if resp, err := tr.RoundTrip(r); resp != nil || !errors.Is(err, credentialhttp.ErrExchange) || served.Load() != 0 {
		t.Fatal("untrusted TLS peer received a request or exposed its native error")
	}
	wantCalls(t, h, offset, call("Get", 1))
}

func TestHTTPRedirectsReenterOriginAdmission(t *testing.T) {
	h := mount(t)
	var otherHits atomic.Int32
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		otherHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(other.Close)
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer redirect" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/same":
			http.Redirect(w, r, "/ok", http.StatusFound)
		case "/cross":
			http.Redirect(w, r, other.URL, http.StatusFound)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(origin.Close)
	tr := start(t, h, origin.URL, credentialhttp.NewBearerTransport, []credential.Lease{bearer("redirect")}, trust(origin))
	client := &http.Client{Transport: tr, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if r.Header.Get("Authorization") != "" || r.Response.Request.Header.Get("Authorization") != "" ||
			via[0].Header.Get("Authorization") != "" {
			return errors.New("redirect received private request headers")
		}
		return nil
	}}
	for _, path := range []string{"/same", "/cross"} {
		before := len(h.Calls())
		r := request(t, bounded(t), http.MethodGet, origin.URL+path, nil)
		resp, err := client.Do(r)
		if path == "/same" {
			if err != nil || resp.StatusCode != http.StatusNoContent {
				t.Fatal("same-origin redirect did not reauthenticate")
			}
			_ = resp.Body.Close()
			wantCalls(t, h, before, call("Get", 1), call("Get", 1))
		} else {
			if !errors.Is(err, credentialhttp.ErrOrigin) || resp != nil || otherHits.Load() != 0 {
				t.Fatal("cross-origin redirect was not refused before dispatch")
			}
			wantCalls(t, h, before, call("Get", 1))
		}
	}
}

func TestHTTPConstructorOptionsFailClosed(t *testing.T) {
	h := mount(t)
	ctx := bounded(t)
	if err := h.Bind(ctx, map[string][]credential.Lease{"api": {bearer("live")}}); err != nil {
		t.Fatal("bind failed")
	}
	var src credential.Source
	if err := h.Start(ctx, func(ctx context.Context) (func(), error) {
		var err error
		src, err = credential.SourceFor(ctx, "api")
		return nil, err
	}); err != nil {
		t.Fatal("source creation failed")
	}
	const origin = "https://api.test"
	for _, opts := range [][]credentialhttp.Option{
		{{}},
		{credentialhttp.WithRootCAs(nil)},
		{credentialhttp.WithRootCAs(x509.NewCertPool()), credentialhttp.WithRootCAs(x509.NewCertPool())},
		{credentialhttp.WithForbiddenRejection(), credentialhttp.WithForbiddenRejection()},
	} {
		tr, err := credentialhttp.NewBasicTransport(src, origin, opts...)
		if tr != nil || !errors.Is(err, credentialhttp.ErrConfiguration) {
			t.Fatal("admitted an invalid trust or rejection policy")
		}
	}
	for _, source := range []credential.Source{nil, struct{ credential.Source }{src}} {
		tr, err := credentialhttp.NewBearerTransport(source, origin)
		if tr != nil || !errors.Is(err, credentialhttp.ErrConfiguration) {
			t.Fatal("a missing or hidden SDK lifetime must fail closed")
		}
	}
	rejected, originErr := credentialhttp.NewBearerTransport(src, "https://%61pi.test")
	if rejected != nil || !errors.Is(originErr, credentialhttp.ErrOrigin) {
		t.Fatal("accepted escaped raw origin")
	}
	var zero credentialhttp.Transport
	b := newBody(bytes.NewReader([]byte("untouched")))
	resp, err := zero.RoundTrip(request(t, ctx, http.MethodPut, origin, b))
	if resp != nil || !errors.Is(err, credentialhttp.ErrConfiguration) || b.count.Load() != 1 {
		t.Fatal("unconstructed transport did not refuse and release the body")
	}
}
