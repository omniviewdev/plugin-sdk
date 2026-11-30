package author_test

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialhttp"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialtest"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

func bearerConsumer(t *testing.T, slots ...string) *credentialtest.Harness {
	t.Helper()
	var opts credential.PluginOpts
	for _, name := range slots {
		opts.Slots = append(opts.Slots, credential.Slot{Name: name, Accepts: []string{credential.TypeBearer}})
	}
	return credentialtest.Mount(t, "images", opts)
}

func token(value string) credential.Lease {
	return credential.Lease{
		Type: credential.TypeBearer, Expiry: credential.Static(), Material: credential.Bearer([]byte(value)),
	}
}

// TestConsumerExample is a runnable example of a managed client, not a fake
// RoundTripper: two TLS requests exercise an authenticated rejection and rotation.
func TestConsumerExample(t *testing.T) {
	assertWorkersLive := countWorkerLifetime(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	h := bearerConsumer(t, "registry")
	script := h.Target(http.StatusUnauthorized, http.StatusOK)
	first, second := "only-for-test-one", "only-for-test-two"
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := first
		if h.Count(credentialtest.Call{Method: credentialtest.MethodTarget}) != 0 {
			want = second
		}
		if r.Header.Get("Authorization") != "Bearer "+want {
			t.Error("target received an unexpected credential (redacted)")
		}
		script.ServeHTTP(w, r)
	}))
	t.Cleanup(target.Close)
	roots := x509.NewCertPool()
	roots.AddCert(target.Certificate())
	if err := h.Bind(ctx, map[string][]credential.Lease{"registry": {token(first), token(second)}}); err != nil {
		t.Fatal(err)
	}
	var client *http.Client
	err := h.Start(ctx, func(create context.Context) (func(), error) {
		src, lookupErr := credential.SourceFor(create, "registry")
		if lookupErr != nil {
			return nil, lookupErr
		}
		transport, transportErr := credentialhttp.NewBearerTransport(src, target.URL, credentialhttp.WithRootCAs(roots))
		if transportErr != nil {
			return nil, transportErr
		}
		client = &http.Client{Transport: transport}
		return client.CloseIdleConnections, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.URL, nil)
	if err != nil {
		t.Fatal("could not construct target request")
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal("managed HTTP call failed") // Never log http.Client's URL-bearing wrapper.
	}
	defer resp.Body.Close()
	assertWorkersLive()
	if resp.StatusCode != http.StatusOK {
		t.Fatal("target did not accept the replacement")
	}
	h.AssertCalls(
		credentialtest.Call{Method: credentialtest.MethodGet, Slot: "registry", Revision: 1},
		credentialtest.Call{Method: credentialtest.MethodTarget},
		credentialtest.Call{Method: credentialtest.MethodInvalidate, Slot: "registry", Revision: 1},
		credentialtest.Call{Method: credentialtest.MethodGet, Slot: "registry", Revision: 2},
		credentialtest.Call{Method: credentialtest.MethodTarget},
	)
}

func startSource(ctx context.Context, t *testing.T, h *credentialtest.Harness, name string) credential.Source {
	t.Helper()
	var source credential.Source
	if err := h.Start(ctx, func(create context.Context) (func(), error) {
		var err error
		source, err = credential.SourceFor(create, name)
		return nil, err
	}); err != nil {
		t.Fatal("could not start generation with bound source", err)
	}
	return source
}

func expectWatch(
	t *testing.T, stream credential.ReplacementStream, revision uint64, status credential.ReplacementStatus,
) {
	t.Helper()
	next, err := stream.Recv()
	if err != nil || next != (credential.Replacement{Revision: revision, Status: status}) {
		t.Fatalf("watch did not deliver %s at revision %d", status, revision)
	}
}

func expectToken(ctx context.Context, t *testing.T, src credential.Source, want string, revision uint64) {
	t.Helper()
	l, err := src.Get(ctx)
	if err != nil {
		t.Fatal("Get did not deliver the expected revision")
	}
	defer l.Wipe()
	v, err := credential.ReadBearer(l.Material)
	if err != nil || !bytes.Equal(v, []byte(want)) || l.Revision != revision {
		t.Fatal("lease mismatch (material redacted)")
	}
}

func TestConsumerWatchClockAndProfileIncarnation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	h := bearerConsumer(t, "api")
	old, next := token("first"), token("second")
	old.RenewAfter = h.Now().Add(time.Minute)
	old.Expiry = credential.Until(h.Now().Add(2 * time.Minute))
	next.Expiry = credential.Until(h.Now().Add(3 * time.Minute))
	if err := h.Bind(ctx, map[string][]credential.Lease{"api": {token("initial"), old, next}}); err != nil {
		t.Fatal(err)
	}
	source := startSource(ctx, t, h, "api")
	stream, err := source.Watch(ctx)
	if err != nil {
		t.Fatal("could not subscribe for replacements")
	}
	defer stream.Close()
	expectWatch(t, stream, 1, credential.StatusActive)
	expectToken(ctx, t, source, "initial", 1)
	if err = h.Rotate("api"); err != nil {
		t.Fatal(err)
	}
	expectWatch(t, stream, 2, credential.StatusActive)
	expectToken(ctx, t, source, "first", 2)
	h.Advance(time.Minute)
	expectWatch(t, stream, 3, credential.StatusActive)
	expectToken(ctx, t, source, "second", 3)
	h.Advance(2 * time.Minute)
	expectWatch(t, stream, 4, credential.StatusExpired)
	if _, err = source.Get(ctx); !errors.Is(err, credential.ErrCredentialRequired) {
		t.Fatal("expired material was not withheld")
	}
	if err = h.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = source.Get(ctx); !errors.Is(err, credential.ErrSourceRetired) {
		t.Fatal("removed profile still has a live source")
	}
	if _, err = stream.Recv(); err == nil {
		t.Fatal("removed profile still has a live watch")
	}
	if err = h.Bind(ctx, map[string][]credential.Lease{"api": {token("incarnation-two")}}); err != nil {
		t.Fatal(err)
	}
	fresh := startSource(ctx, t, h, "api")
	expectToken(ctx, t, fresh, "incarnation-two", 1)
	if _, err = source.Get(ctx); !errors.Is(err, credential.ErrSourceRetired) {
		t.Fatal("recreation revived the old generation")
	}
	h.Retire()
	h.Retire()
	if _, err = fresh.Get(ctx); err == nil {
		t.Fatal("retirement failed to fence the recreated source")
	}
}

func TestConsumerRejectsAnyWithdrawnParentAndProjectsErrors(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	h := bearerConsumer(t, "parent", "child")
	a, b := token("parent-canary"), token("child-canary")
	a.Handle = []byte("host-handle")
	b.ParentLeases = [][]byte{[]byte("other-parent"), a.Handle}
	if err := h.Bind(ctx, map[string][]credential.Lease{"parent": {a}, "child": {b}}); err != nil {
		t.Fatal(err)
	}
	child := startSource(ctx, t, h, "child")
	expectToken(ctx, t, child, "child-canary", 1)
	if err := h.Withdraw("parent"); err != nil {
		t.Fatal(err)
	}
	if _, err := child.Get(ctx); !errors.Is(err, credential.ErrCredentialRequired) {
		t.Fatal("a withdrawn second parent did not fence child delivery")
	}
	if err := h.Bind(ctx, nil); err != nil {
		t.Fatal(err)
	}
	err := h.Start(ctx, func(create context.Context) (func(), error) {
		_, missing := credential.SourceFor(create, "child")
		return nil, missing
	})
	if resourcev2.ErrorCode(err) != "UNAUTHORIZED" {
		t.Fatal("missing slot was not mapped at native startup")
	}
}
