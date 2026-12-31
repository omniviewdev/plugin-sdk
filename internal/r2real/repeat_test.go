package main

import (
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"
)

type outside struct {
	n    int
	next http.RoundTripper
}

func (o *outside) RoundTrip(r *http.Request) (*http.Response, error) {
	o.n++
	return o.next.RoundTrip(r)
}

// Where a hidden copy can be counted, and what switches it off.
func TestWhereCopiesAreSeen(t *testing.T) {
	for _, c := range []struct {
		name, method, body, header string
		value                      []string
		noGetBody                  bool
	}{
		{"POST, body, key", "POST", "x", "Idempotency-Key", []string{"k"}, false},
		{"POST, body, key, GetBody nil", "POST", "x", "Idempotency-Key", []string{"k"}, true},
		{"POST, no body, key", "POST", "", "Idempotency-Key", []string{"k"}, true},
		{"DELETE, no body, key", "DELETE", "", "Idempotency-Key", []string{"k"}, true},
		{"DELETE, no body, no key", "DELETE", "", "", nil, true},
		{"POST, body, X-Idempotency-Key", "POST", "x", "X-Idempotency-Key", []string{"k"}, false},
		{"POST, body, key of another name", "POST", "x", "X-Request-Token", []string{"k"}, false},
	} {
		var arrived atomic.Int32
		drop := atomic.Bool{}
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			arrived.Add(1)
			if drop.CompareAndSwap(true, false) {
				conn, _, _ := w.(http.Hijacker).Hijack() //nolint:errcheck // A server of HTTP/1 can hijack.
				conn.Close()
			}
		}))
		o := &outside{next: &http.Transport{}}
		client := &http.Client{Transport: o}
		res, _ := client.Get(s.URL)
		res.Body.Close()
		o.n = 0
		arrived.Store(0)
		drop.Store(true)
		req, _ := http.NewRequest(c.method, s.URL, strings.NewReader(c.body))
		if c.header != "" {
			req.Header[http.CanonicalHeaderKey(c.header)] = c.value
		}
		if c.noGetBody {
			req.GetBody = nil
		}
		wrote := 0
		req = req.WithContext(
			httptrace.WithClientTrace(
				t.Context(),
				&httptrace.ClientTrace{WroteRequest: func(httptrace.WroteRequestInfo) { wrote++ }},
			),
		)
		res, err := client.Do(req)
		if err == nil {
			res.Body.Close()
		}
		t.Logf(
			"| %-32s | arrived %d | a wrapping transport counts %d | httptrace counts %d | error %v",
			c.name,
			arrived.Load(),
			o.n,
			wrote,
			err != nil,
		)
		s.Close()
	}
}
