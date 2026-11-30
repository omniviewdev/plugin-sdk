package credentialhttp

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/internal/httplifetime"
)

type gateKey struct{}

type sendGate struct {
	ctx     context.Context
	check   func(time.Time) error
	expires time.Time
	expired atomic.Bool // an actual header write was refused, not merely a late network error
}

const dialTimeout = 30 * time.Second

func newWire(roots *x509.CertPool) *http.Transport {
	// Never clone the mutable http.DefaultTransport. A fresh connection per
	// attempt prevents net/http's implicit same-lease retries (including
	// those triggered by Idempotency-Key). HTTP/2's opt-in frame debugging
	// can log headers; HTTP/1 idle reads can log unsolicited peer text.
	var protocols http.Protocols
	protocols.SetHTTP1(true)
	dialer := &tls.Dialer{NetDialer: &net.Dialer{Timeout: dialTimeout}, Config: &tls.Config{
		MinVersion: tls.VersionTLS12, RootCAs: roots, NextProtos: []string{"http/1.1"},
	}}
	return &http.Transport{
		Protocols: &protocols, DisableKeepAlives: true, ExpectContinueTimeout: time.Second,
		DisableCompression: true, // The rejection drain bounds actual bytes, even for encoded bodies.
		DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			gate, ok := ctx.Value(gateKey{}).(*sendGate)
			if !ok {
				return nil, ErrExchange
			}
			// Transport can detach its dial from request cancellation for a
			// future borrower. This single-use dial has no future borrower.
			conn, err := dialer.DialContext(gate.ctx, network, addr)
			if err != nil {
				return nil, err
			}
			verified, ok := conn.(*tls.Conn)
			if !ok {
				_ = conn.Close()
				return nil, ErrExchange
			}
			return &fencedConn{Conn: verified, gate: gate, ready: make(chan struct{})}, nil
		},
	}
}

// A slow dial, handshake or request-body read can outlast admission. Check
// the original generation on each write, and expiry on all header writes.
// Don't let net/http's pre-request idle reader log unsolicited peer bytes.
// No connection is reused, so it never re-enters an idle read after a send.
// Only admit a response after the complete authenticated header was sent.
type fencedConn struct {
	// net/http uses ConnectionState to publish the verified Response.TLS.
	*tls.Conn
	gate    *sendGate
	once    sync.Once
	ready   chan struct{}
	started bool // published by closing ready
	matched int  // header delimiter prefix; accessed only by the HTTP/1 writer
}

func (c *fencedConn) Read(p []byte) (int, error) {
	<-c.ready
	if !c.started {
		return 0, net.ErrClosed
	}
	return c.Conn.Read(p)
}

const headerEnd = "\r\n\r\n"

func (c *fencedConn) Write(p []byte) (int, error) {
	var expires time.Time
	if c.matched != len(headerEnd) {
		expires = c.gate.expires
	}
	if err := c.gate.check(expires); err != nil {
		if errors.Is(err, credential.ErrLeaseExpired) {
			c.gate.expired.Store(true)
		}
		return 0, err
	}
	n, err := c.Conn.Write(p)
	c.wrote(p[:n])
	return n, err
}

func (c *fencedConn) wrote(p []byte) {
	if c.matched == len(headerEnd) {
		return
	}
	for _, b := range p {
		switch b {
		case headerEnd[c.matched]:
			c.matched++
			if c.matched == len(headerEnd) {
				c.once.Do(func() { c.started = true; close(c.ready) })
				return
			}
		case '\r':
			c.matched = 1
		default:
			c.matched = 0
		}
	}
}

func (c *fencedConn) Close() error {
	c.once.Do(func() { close(c.ready) })
	return c.Conn.Close()
}

func nativeError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	case errors.Is(err, context.Canceled):
		return context.Canceled
	default:
		return ErrExchange
	}
}

// net/http can be waiting for the upload writer when the peer stops reading.
// Close the caller's body on cancellation to unblock Read. Its Close is not
// required to be idempotent; both this path and net/http use the same once.
type uploadBody struct {
	io.Reader
	stop  func() bool
	close func() error
}

func cancelableUpload(ctx context.Context, body io.ReadCloser) io.ReadCloser {
	if body == nil || body == http.NoBody {
		return body
	}
	closeOnce := sync.OnceValue(body.Close)
	stop := context.AfterFunc(ctx, func() { _ = closeOnce() })
	return &uploadBody{Reader: body, stop: stop, close: closeOnce}
}

func (b *uploadBody) Close() error {
	b.stop()
	return b.close()
}

type flight struct {
	response *http.Response
	cancel   context.CancelFunc
}

const (
	maxDrainBytes = 8 << 10
	maxDrainTime  = 250 * time.Millisecond
)

func (f flight) discard(drain bool) {
	if f.response == nil {
		return
	}
	if drain && f.response.Body != http.NoBody {
		// A byte limit alone cannot bound a peer that never sends the next
		// byte. Cancel only this attempt; the retry has its own context.
		timer := time.AfterFunc(maxDrainTime, f.cancel)
		_, _ = io.CopyN(io.Discard, f.response.Body, maxDrainBytes)
		timer.Stop()
	}
	f.cancel()
	_ = f.response.Body.Close()
}

type responseBody struct {
	redacted
	raw      io.ReadCloser
	scope    httplifetime.Scope
	cancel   context.CancelFunc
	complete atomic.Bool // The peer's body was read to its clean end while the source was live.
}

func (b *responseBody) release() { b.cancel(); b.scope.Release() }

func (b *responseBody) Read(p []byte) (int, error) {
	if err := b.scope.Check(time.Time{}); err != nil {
		b.release()
		return 0, err
	}
	n, err := b.raw.Read(p)
	if err != nil {
		b.release()
		if err != io.EOF { //nolint:errorlint // A wrapped EOF can be a framing failure, not clean end-of-body.
			err = nativeError(err)
		}
	}
	if fence := b.scope.Check(time.Time{}); fence != nil {
		b.release()
		return n, fence
	}
	if err == io.EOF { //nolint:errorlint // Only the bare sentinel is a clean end-of-body.
		b.complete.Store(true)
	}
	return n, err
}

// Close reports a source fence or native failure, except after a complete,
// successful read: net/http's Close is then nil, whatever the caller's context
// or the source did afterwards. A body not read to its end still reports both.
func (b *responseBody) Close() error {
	b.release() // Interrupt any concurrent blocked Read before waiting on Close.
	err := nativeError(b.raw.Close())
	if b.complete.Load() {
		return err
	}
	if fence := b.scope.Check(time.Time{}); fence != nil {
		return fence
	}
	return err
}
