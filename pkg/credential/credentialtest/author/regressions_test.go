package author_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialtest"
)

// A detach which was never acknowledged leaves the generation registered, so
// the harness must keep reporting it as started instead of letting a second
// Start join it and silently skip create.
func TestFailedRemoveKeepsTheGenerationStarted(t *testing.T) {
	h := bearerConsumer(t, "api")
	ctx := providerContext(t)
	providerOK(t, "bind", h.Bind(ctx, map[string][]credential.Lease{"api": {token(providerMarker)}}))
	startSource(ctx, t, h, "api")
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := h.Remove(canceled); err == nil {
		t.Fatal("Remove with a canceled context detached the profile")
	}
	var created atomic.Bool
	err := h.Start(ctx, func(context.Context) (func(), error) { created.Store(true); return func() {}, nil })
	if err == nil || created.Load() {
		t.Fatal("a second Start silently skipped create after a failed Remove")
	}
}

// A replacement which Get could not deliver is never announced as active.
func TestWatchNeverAnnouncesAReplacementGetWouldRefuse(t *testing.T) {
	t.Run("depends on a withdrawn grant", func(t *testing.T) {
		h := bearerConsumer(t, "parent", "child")
		ctx := providerContext(t)
		parent := token("parent")
		parent.Handle = []byte("parent-handle")
		first, second := token("first"), token("second")
		second.ParentLeases = [][]byte{parent.Handle}
		providerOK(t, "bind", h.Bind(ctx, map[string][]credential.Lease{"parent": {parent}, "child": {first, second}}))
		stream, err := startSource(ctx, t, h, "child").Watch(ctx)
		providerOK(t, "watch", err)
		defer stream.Close()
		expectWatch(t, stream, 1, credential.StatusActive)
		providerOK(t, "withdraw", h.Withdraw("parent"))
		providerOK(t, "rotate", h.Rotate("child"))
		expectWatch(t, stream, 3, credential.StatusUnbound) // Not an Active revision 2 first.
	})
	for _, tc := range []struct {
		name  string
		renew time.Duration // RenewAfter of the first lease; zero leaves it expiry-driven.
		first time.Duration // Expiry of the first lease.
	}{
		{"expired when its predecessor expires", 0, 5 * time.Minute},
		{"expired when its predecessor is due for renewal", time.Minute, time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := bearerConsumer(t, "api")
			ctx := providerContext(t)
			start := h.Now()
			lease := func(value string, expires time.Duration) credential.Lease {
				l := token(value)
				l.Expiry = credential.Until(start.Add(expires))
				return l
			}
			first, short, last := lease("first", tc.first), lease("short", 8*time.Minute), lease("last", time.Hour)
			if tc.renew != 0 {
				first.RenewAfter = start.Add(tc.renew)
				short = lease("short", 2*time.Minute)
			}
			providerOK(t, "bind", h.Bind(ctx, map[string][]credential.Lease{"api": {first, short, last}}))
			source := startSource(ctx, t, h, "api")
			stream, err := source.Watch(ctx)
			providerOK(t, "watch", err)
			defer stream.Close()
			expectWatch(t, stream, 1, credential.StatusActive)
			h.Advance(10 * time.Minute)
			expectWatch(t, stream, 3, credential.StatusActive) // The expired revision 2 is skipped.
			expectToken(ctx, t, source, "last", 3)
		})
	}
}

// Refusing an attempt before the plugin is called spends nothing: the pending
// continuation stays spendable, however many times the refusal repeats.
func TestPreDispatchRefusalKeepsThePendingReceipt(t *testing.T) {
	issuer := pollingIssuer(func(fetched) {})
	h := credentialtest.Mount(t, "poll", credential.PluginOpts{
		Issuers: []credential.Issuer{issuer},
		Slots:   []credential.Slot{{Name: "root", Accepts: []string{credential.TypeBearer}}},
	})
	ctx := providerContext(t)
	root := token("root")
	root.Handle = []byte("root-handle")
	providerOK(t, "bind", h.Bind(ctx, map[string][]credential.Lease{"root": {root}}))
	if _, err := h.Discover(ctx, "poll"); err != nil {
		t.Fatal("discovery did not complete")
	}
	attempt := upstream(h, func(l *credential.Lease) { l.Handle, l.ParentLeases = []byte("input"), [][]byte{root.Handle} })
	pending, err := h.Issue(ctx, "poll", "only", attempt)
	providerOK(t, "first attempt", err)
	providerOK(t, "withdraw the grant behind the input", h.Withdraw("root"))
	h.Advance(pending.RetryAfter)
	issues := h.Count(credentialtest.Call{Method: credentialtest.MethodIssue, Issuer: "poll"})
	for range 2 {
		if _, err = h.Resume(ctx, pending, attempt); !errors.Is(err, credential.ErrAccessRequired) {
			t.Fatalf("the refused resume did not keep its receipt: %v", err)
		}
	}
	if h.Count(credentialtest.Call{Method: credentialtest.MethodIssue, Issuer: "poll"}) != issues {
		t.Fatal("a refused resume reached the plugin")
	}
}
