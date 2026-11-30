package credentialhttp //nolint:testpackage // The wire is private; only an in-package test controls the read.

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialtest"
)

// controlledRead is the response body underneath the adapter. It signals from inside its Read, then
// blocks until the request's context ends, as net/http's own body does.
type controlledRead struct {
	ctx     context.Context
	entered chan struct{}
	once    sync.Once
}

func (b *controlledRead) Read([]byte) (int, error) {
	b.once.Do(func() { close(b.entered) })
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (*controlledRead) Close() error { return nil }

type streamWire struct{ body *controlledRead }

func (w streamWire) RoundTrip(r *http.Request) (*http.Response, error) {
	w.body.ctx = r.Context()
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: w.body}, nil
}

// Retiring the source interrupts a read which is already blocked inside the underlying body. The
// signal comes from inside that read, so retirement cannot slip in before the read starts; a call
// started after retirement is covered separately by TestHTTPRemoveDuringResponseStream.
func TestRetirementInterruptsABlockedBodyRead(t *testing.T) {
	h := credentialtest.Mount(t, "httpconsumer", credential.PluginOpts{
		Slots: []credential.Slot{{Name: "api", Accepts: []string{credential.TypeBearer}}}})
	ctx, cancel := context.WithTimeout(t.Context(), exchangeWatchdog)
	defer cancel()
	one := credential.Lease{Type: credential.TypeBearer, Expiry: credential.Static(),
		Material: credential.Bearer([]byte("one"))}
	if err := h.Bind(ctx, map[string][]credential.Lease{"api": {one}}); err != nil {
		t.Fatal("could not bind the source")
	}
	var tr *Transport
	if err := h.Start(ctx, func(create context.Context) (func(), error) {
		source, err := credential.SourceFor(create, "api")
		if err != nil {
			return nil, err
		}
		tr, err = newTransport(source, "https://api.test", credential.TypeBearer, nil)
		return tr.CloseIdleConnections, err
	}); err != nil {
		t.Fatal("could not start the consumer")
	}
	body := &controlledRead{entered: make(chan struct{})}
	tr.wire.RegisterProtocol("https", streamWire{body})
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.test/", nil)
	if err != nil {
		t.Fatal("could not construct the request")
	}
	resp, err := tr.RoundTrip(request)
	if err != nil {
		t.Fatal("could not start the response stream")
	}
	defer resp.Body.Close()
	read := make(chan error, 1)
	go func() {
		var b [1]byte
		_, readErr := resp.Body.Read(b[:])
		read <- readErr
	}()
	awaitEvent(t, body.entered, "the underlying body read to block")
	if err = h.Remove(ctx); err != nil {
		t.Fatal("could not retire the generation")
	}
	select {
	case readErr := <-read:
		if !errors.Is(readErr, credential.ErrSourceRetired) {
			t.Fatalf("retirement did not interrupt the blocked read with ErrSourceRetired: %v", readErr)
		}
	case <-ctx.Done():
		t.Fatal("retirement did not interrupt the blocked body read")
	}
}
