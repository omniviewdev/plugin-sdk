package credentialhttp_test

import (
	"bytes"
	"context"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialhttp"
)

type capture struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *capture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Write(p)
}

func (c *capture) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

const (
	privateToken  = "private-http-material-canary"
	privateHeader = "private-http-header-canary"
	privateQuery  = "private-http-query-canary"
	privatePeer   = "private-http-peer-canary"
	privateHandle = "private-http-receipt-canary"
)

func TestNoCredentialOrPeerTextInHTTPDiagnostics(t *testing.T) {
	var logs capture
	recorder := captureDiagnostics(t, &logs)
	h := mount(t)
	var served, callbacks atomic.Int32
	s, stop := diagnosticTarget(t, &served)
	l := bearer(privateToken)
	l.Handle = []byte(privateHandle)
	tr := start(t, h, s.URL, credentialhttp.NewBearerTransport, []credential.Lease{l}, trust(s))
	traced := httptrace.WithClientTrace(bounded(t), &httptrace.ClientTrace{
		WroteHeaderField: func(_ string, values []string) {
			callbacks.Add(1)
			// A caller's sink would now have the material. Use the capture,
			// never t.Log or the process logger.
			_, _ = fmt.Fprint(&logs, values)
		},
		GotConn: func(httptrace.GotConnInfo) { callbacks.Add(1) },
	})
	assertPrivateRendering(t, tr, &logs)
	for _, path := range []string{"/error", "/body", "/extra"} {
		r := request(t, traced, http.MethodGet, s.URL+path+"?q="+privateQuery, nil)
		r.Header.Set("X-Test", privateHeader)
		assertDiagnosticExchange(t, tr, r, &logs)
	}
	r := request(t, traced, http.MethodGet, s.URL+"/?q="+privateQuery, nil)
	r.Header["aUtHoRiZaTiOn"] = []string{privateHeader}
	_, err := tr.RoundTrip(r)
	if !errors.Is(err, credentialhttp.ErrHeaderConflict) {
		t.Fatal("existing authentication header was not refused")
	}
	assertClean(t, err.Error())
	h.Retire()
	stop()
	if callbacks.Load() != 0 || served.Load() != 3 {
		t.Fatal("caller httptrace observed a private exchange or target missed canaries")
	}
	assertClean(t, logs.String())
	gotGet := false
	for _, span := range recorder.Ended() {
		gotGet = gotGet || strings.HasSuffix(span.Name(), "CredentialHost/Get")
		assertClean(t, fmt.Sprint(span.Name(), span.Attributes(), span.Status(), span.Events(), span.Links()))
	}
	if !gotGet {
		t.Fatal("missing positive control for exported credential Get spans")
	}
}

func captureDiagnostics(t *testing.T, logs *capture) *tracetest.SpanRecorder {
	t.Helper()
	oldWriter := log.Writer()
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(oldWriter) })
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		ctx, cancel := context.WithTimeout(context.Background(), watchdog)
		defer cancel()
		_ = provider.Shutdown(ctx)
	})
	return recorder
}

func diagnosticTarget(t *testing.T, served *atomic.Int32) (*httptest.Server, func()) {
	t.Helper()
	exits := make(chan struct{}, 3)
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+privateToken || r.Header.Get("X-Test") != privateHeader ||
			r.URL.Query().Get("q") != privateQuery {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		served.Add(1)
		defer func() { exits <- struct{}{} }()
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error("test target failed to hijack verified connection")
			return
		}
		defer conn.Close()
		_ = conn.SetWriteDeadline(time.Now().Add(watchdog))
		switch r.URL.Path {
		case "/error":
			// The native parsing error quotes the untrusted status.
			_, _ = fmt.Fprintf(rw, "HTTP/1.1 %s\r\n\r\n", privatePeer)
		case "/body":
			// The parse error happens after headers and after a valid byte.
			_, _ = fmt.Fprintf(rw, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n1\r\nx\r\n0\r\n%s\r\n\r\n",
				privatePeer)
		default:
			// A pooled net/http idle reader can log unsolicited peer bytes.
			_, _ = fmt.Fprintf(rw, "HTTP/1.1 204 OK\r\n\r\n%s", privatePeer)
		}
		_ = rw.Flush()
	}))
	stop := sync.OnceFunc(func() {
		s.Close()
		for range served.Load() {
			await(t, exits, "hijacked diagnostic target exit")
		}
	})
	t.Cleanup(stop)
	return s, stop
}

func assertDiagnosticExchange(t *testing.T, tr *credentialhttp.Transport, r *http.Request, logs *capture) {
	t.Helper()
	resp, err := tr.RoundTrip(r)
	if r.URL.Path == "/error" {
		if resp != nil || !errors.Is(err, credentialhttp.ErrExchange) {
			t.Fatal("malformed peer status lost fixed exchange error")
		}
		assertClean(t, err.Error())
		return
	}
	if err != nil || resp.Request != r || resp.Request.Header.Get("Authorization") != "" {
		t.Fatal("HTTP response exposed a private request or lost valid headers")
	}
	if r.URL.Path == "/body" {
		assertPrivateRendering(t, resp.Body, logs)
		_, err = io.Copy(io.Discard, resp.Body)
		if !errors.Is(err, credentialhttp.ErrExchange) {
			t.Fatal("streaming peer parse error lost fixed exchange error")
		}
		assertClean(t, err.Error())
	}
	if err = resp.Body.Close(); err != nil {
		assertClean(t, err.Error())
	}
}

func assertPrivateRendering(t *testing.T, v any, logs *capture) {
	t.Helper()
	for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
		if text := fmt.Sprintf(format, v); text != "[REDACTED]" {
			t.Fatal("HTTP value did not redact formatting")
		}
	}
	j, err := json.Marshal(v)
	if err != nil || string(j) != `"[REDACTED]"` {
		t.Fatal("HTTP value did not redact JSON")
	}
	slog.New(slog.NewTextHandler(logs, nil)).Info("protected HTTP value", "value", v)
	slog.New(slog.NewJSONHandler(logs, nil)).Info("protected HTTP value", "value", v)
	var encoded bytes.Buffer
	err = gob.NewEncoder(&encoded).Encode(v)
	if err == nil {
		t.Fatal("HTTP value admitted gob serialization")
	}
	assertClean(t, err.Error())
	assertClean(t, encoded.String())
}

func assertClean(t *testing.T, value string) {
	t.Helper()
	for i, private := range []string{privateToken, privateHeader, privateQuery, privatePeer, privateHandle} {
		if strings.Contains(value, private) {
			t.Fatalf("HTTP diagnostic disclosed protected canary %d", i)
		}
	}
}
