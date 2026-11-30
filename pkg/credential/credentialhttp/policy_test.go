package credentialhttp //nolint:testpackage // Exercise wire policy without resolving hostile names.

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
)

func TestCanonicalOrigin(t *testing.T) {
	for raw, want := range map[string]string{
		"HTTPS://API.Example.TEST:443/": "api.example.test", "https://xn--bcher-kva.example": "xn--bcher-kva.example",
		"https://localhost:65535": "localhost:65535", "https://127.0.0.1:1": "127.0.0.1:1",
		"https://[2001:0DB8:0000:0000:0000:0000:0000:0001]:443": "[2001:0db8:0000:0000:0000:0000:0000:0001]",
		"https://[::1]:8443": "[::1]:8443",
	} {
		got, ok := parseOrigin(raw)
		if !ok || got != want {
			t.Errorf("canonical origin mismatch for %s", raw)
		}
	}
	for i, raw := range []string{
		"", "api.test", "https:api.test", "http://api.test", "https://", "https:///api.test", "https://api.test//",
		"https://api.test/path", "https://api.test?", "https://api.test#", "https://api.test/?q=1", "https://@api.test",
		"https://user:pass@api.test", "https://api.test%3a443", "https://%61pi.test", "https://b%C3%BCcher.test",
		"https://bücher.test", "httpſ://api.test", "https://*.api.test", "https://.api.test", "https://api.test.",
		"https://api..test", "https://-api.test", "https://api-.test", "https://api_test",
		"https://" + strings.Repeat("a", 64) + ".test",
		"https://" + strings.Repeat(strings.Repeat("a", 63)+".", 4) + "test", "https://api.test\\other", "https://api.test\r",
		"https://api.test:", "https://api.test:0", "https://api.test:65536", "https://api.test:+443", "https://api.test:0443",
		"https://api.test:abc", "https://api.test:4_43", "https://api.test:443:443", "https://2001:db8::1", "https://[other]",
		"https://[::1]suffix", "https://[::1", "https://[::1%25eth0]", "https://[::ffff:127.0.0.1]", "https://[127.0.0.1]",
		"https://127.1", "https://0177.0.0.1", "https://2130706433", "https://0x7f000001", "https://0x7f.0x1",
	} {
		if _, ok := parseOrigin(raw); ok {
			t.Errorf("admitted forbidden raw origin at index %d", i)
		}
	}
}

func TestRequestAuthorityForms(t *testing.T) {
	tr := &Transport{authority: "api.test"}
	for _, host := range []string{"api.test", "API.Test:443"} {
		for _, override := range []string{"", "API.TEST", "Api.Test:443"} {
			u := &url.URL{Scheme: "HTTPS", Host: host, Path: "/v1/items", RawQuery: "id=1%202"}
			r := &http.Request{URL: u, Host: override}
			if err := tr.admit(r); err != nil {
				t.Fatalf("refused canonical-equivalent HTTPS authority: %v", err)
			}
		}
	}
	v6 := &Transport{authority: "[2001:0db8::1]"}
	for _, tc := range []struct {
		host, override string
		allowed        bool
	}{
		{"[2001:0DB8::1]:443", "[2001:0db8::1]", true},
		{"[2001:db8::1]", "", false},
		{"[2001:0db8:0:0:0:0:0:1]", "", false},
		{"[2001:0db8::1]", "[2001:db8::1]", false},
	} {
		r := &http.Request{URL: &url.URL{Scheme: "https", Host: tc.host}, Host: tc.override}
		if (v6.admit(r) == nil) != tc.allowed {
			t.Fatal("IPv6 admission must preserve spelling except ASCII case and default port")
		}
	}
	for i, change := range []func(*http.Request){
		func(r *http.Request) { r.URL.Scheme = "http" }, func(r *http.Request) { r.URL.User = url.User("") },
		func(r *http.Request) { r.URL.Opaque = "//other.test/" }, func(r *http.Request) { r.URL.OmitHost = true },
		func(r *http.Request) { r.URL.Host = "other.api.test" }, func(r *http.Request) { r.URL.Host = "api.test:444" },
		func(r *http.Request) { r.URL.Host = "api.test." }, func(r *http.Request) { r.URL.Host = "%61pi.test" },
		func(r *http.Request) { r.Host = "other.test" }, func(r *http.Request) { r.Host = "api.test:80" },
		func(r *http.Request) { r.Method = "TRACE" }, func(r *http.Request) { r.Method = "cOnNeCt" },
		func(r *http.Request) { r.Method = "GET /path" }, func(r *http.Request) { r.RequestURI = "https://other.test" },
		func(r *http.Request) { r.URL.Path = "//other.test" }, func(r *http.Request) { r.URL.Path = "https://other.test" },
		func(r *http.Request) { r.URL.Path = `/\other.test` }, func(r *http.Request) { r.URL.RawPath = "%2f" },
		func(r *http.Request) { r.URL.RawQuery = "a=1 HTTP/1.0" },
		func(r *http.Request) { r.URL.RawQuery = "x=1\r\nHost: y" },
		func(r *http.Request) { r.Header["aUtHoRiZaTiOn"] = nil },
		func(r *http.Request) { r.Header["hOSt"] = []string{"other.test"} },
		func(r *http.Request) { r.Header["pRoXy-Authorization"] = []string{"x"} },
		func(r *http.Request) { r.Header["upgrade"] = []string{"h2c"} },
		func(r *http.Request) { r.Header["content-length"] = []string{"1"} },
		func(r *http.Request) { r.Header["trailer"] = []string{"Host"} },
		func(r *http.Request) { r.Header[":authority"] = []string{"other.test"} },
		func(r *http.Request) { r.Header["x-forwarded-host"] = []string{"other.test"} },
		func(r *http.Request) { r.Header.Set("X-Test", "note\r\nHost: other.test") },
		func(r *http.Request) { r.Trailer = http.Header{"authorization": nil} },
	} {
		r := &http.Request{URL: &url.URL{Scheme: "https", Host: "api.test", Path: "/"}, Header: make(http.Header)}
		change(r)
		if err := tr.admit(r); err == nil {
			t.Errorf("admitted ambiguous request at index %d", i)
		}
	}
	// net/url can discard original spelling; RoundTrip has no raw input to
	// recover. It refuses both decoded non-ASCII and any surviving percent.
	u, err := url.Parse("https://b%C3%BCcher.test")
	if err != nil || u.Host != "bücher.test" || tr.admit(&http.Request{URL: u}) == nil {
		t.Fatal("did not refuse decoded non-ASCII authority")
	}
}

func TestClosedAuthenticationForms(t *testing.T) {
	for i, lease := range []credential.Lease{
		{Type: credential.TypeBearer, Material: credential.Bearer([]byte("="))},
		{Type: credential.TypeBearer, Material: credential.Bearer([]byte("a=b"))},
		{Type: credential.TypeBearer, Material: credential.Bearer([]byte("token\r\nX: value"))},
		{Type: credential.TypeBasic, Material: credential.Basic([]byte("user:extra"), []byte("pass"))},
		{Type: credential.TypeBasic, Material: credential.Basic([]byte("user"), []byte("pass\x7f"))},
		{Type: credential.TypeBasic, Material: credential.Basic(nil, []byte("pass"))},
	} {
		if h, err := authorization(lease.Type, lease); h != "" || !errors.Is(err, credential.ErrInvalidMaterial) {
			t.Errorf("admitted unsafe HTTP credential form at index %d", i)
		}
	}
	if h, err := authorization(credential.TypeBearer, credential.Lease{Type: credential.TypeOAuthTokenSet,
		Material: credential.Bearer([]byte("not-a-projection"))}); h != "" || !errors.Is(err, credential.ErrInvalidMaterial) {
		t.Fatal("a matching field is not an authorized type projection")
	}
}

func TestReplayRequiresNewerRevisionBeforeOpeningBody(t *testing.T) {
	opened := 0
	r := &http.Request{Method: http.MethodPut, Body: io.NopCloser(strings.NewReader("one"))}
	r.GetBody = func() (io.ReadCloser, error) {
		opened++
		return io.NopCloser(strings.NewReader("two")), nil
	}
	defer r.Body.Close()
	for _, rev := range []uint64{7, 8} {
		if body, ok := replacementBody(r, 8, rev); body != nil || ok || opened != 0 {
			t.Fatal("same or older revision borrowed a replay body")
		}
	}
	body, ok := replacementBody(r, 8, 9)
	if !ok || opened != 1 || body == r.Body {
		t.Fatal("new revision did not take a fresh replay body")
	}
	_ = body.Close()
}

type drainReader struct {
	*bytes.Reader
	closed bool
}

func (b *drainReader) Close() error { b.closed = true; return nil }

func TestDiscardBoundsAndCloses(t *testing.T) {
	for _, size := range []int{512, 64 << 10} {
		r := &drainReader{Reader: bytes.NewReader(make([]byte, size))}
		ctx, cancel := context.WithCancel(t.Context())
		f := flight{response: &http.Response{Body: r}, cancel: cancel}
		f.discard(true)
		if read := size - r.Len(); read != min(size, 8192) || !r.closed || ctx.Err() == nil {
			t.Fatalf("rejection drain read %d bytes; closed=%t", read, r.closed)
		}
	}
}

func TestWireHasNoAmbientTransportPolicy(t *testing.T) {
	w := newWire(nil)
	defer w.CloseIdleConnections()
	if w.Proxy != nil || w.ProxyConnectHeader != nil || w.GetProxyConnectHeader != nil || !w.DisableKeepAlives ||
		!w.Protocols.HTTP1() || w.Protocols.HTTP2() || w.Protocols.UnencryptedHTTP2() {
		t.Fatal("wire transport could proxy, reuse a lease implicitly, or enable frame logging")
	}
}

func TestResponseGateWaitsForCompleteRequestHeaders(t *testing.T) {
	for split := 0; split <= 4; split++ {
		c := &fencedConn{ready: make(chan struct{})}
		c.wrote([]byte("GET / HTTP/1.1\r\nHost: example.test\r\nAuthorization: Bearer token"))
		c.wrote([]byte("\r\n\r\n"[:split]))
		select {
		case <-c.ready:
			if split != 4 {
				t.Fatal("early peer reply admitted before full header")
			}
		default:
			if split == 4 {
				t.Fatal("complete header did not admit response")
			}
		}
		c.wrote([]byte("\r\n\r\n"[split:]))
		c.wrote([]byte("body"))
		if !c.started {
			t.Fatal("split header delimiter was missed")
		}
	}
}
