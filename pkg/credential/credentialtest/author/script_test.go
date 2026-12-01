package author_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
)

// A bad lease script must fail at Bind with a clear, material-free error. The
// same script used to bind quietly and then fail every Get with an opaque
// Internal status, which tells an author nothing about the test's own mistake.
func TestBindRejectsScriptsTheSDKWouldRefuseLater(t *testing.T) {
	h := bearerConsumer(t, "api")
	ctx := providerContext(t)
	valid := func(mutate func(*credential.Lease)) credential.Lease {
		l := token(providerMarker)
		if mutate != nil {
			mutate(&l)
		}
		return l
	}
	oversized := make([]byte, 64<<10+1)
	for _, tc := range []struct {
		name  string
		slots map[string][]credential.Lease
		class error  // nil: only the text identifies the rule
		text  string // a fixed phrase naming the broken rule
	}{
		{"undeclared slot", map[string][]credential.Lease{"typo": {valid(nil)}}, credential.ErrUnknownSlot, ""},
		{"no leases", map[string][]credential.Lease{"api": nil}, nil, "at least one lease"},
		{"type the slot does not accept", map[string][]credential.Lease{"api": {valid(func(l *credential.Lease) {
			l.Type, l.Material = credential.TypeBasic, credential.Basic([]byte("user"), []byte(providerMarker))
		})}}, credential.ErrInvalidMaterial, "does not accept the lease type"},
		{"missing material", map[string][]credential.Lease{"api": {valid(func(l *credential.Lease) { l.Material = nil })}},
			credential.ErrInvalidMaterial, "material is missing"},
		{"missing required field", map[string][]credential.Lease{"api": {valid(func(l *credential.Lease) {
			l.Material = credential.Bearer(nil)
		})}}, credential.ErrInvalidMaterial, "required material field"},
		{"undeclared field", map[string][]credential.Lease{"api": {valid(func(l *credential.Lease) {
			l.Material["extra"] = []byte(providerMarker)
		})}}, credential.ErrInvalidMaterial, "does not declare"},
		{"oversized field", map[string][]credential.Lease{"api": {valid(func(l *credential.Lease) {
			l.Material = credential.Bearer(oversized)
		})}}, credential.ErrInvalidMaterial, "size limit"},
		{"unspecified expiry", map[string][]credential.Lease{"api": {valid(func(l *credential.Lease) {
			l.Expiry = credential.Expiry{}
		})}}, nil, "expiry is required"},
		{"lifetime bound without a finite expiry", map[string][]credential.Lease{"api": {valid(func(l *credential.Lease) {
			l.MaxTTL = time.Minute
		})}}, credential.ErrInvalidMaterial, "finite expiry"},
		{"repeated revision", map[string][]credential.Lease{"api": {
			valid(func(l *credential.Lease) { l.Revision = 5 }), valid(func(l *credential.Lease) { l.Revision = 5 }),
		}}, nil, "strictly greater"},
		{"decreasing revision", map[string][]credential.Lease{"api": {
			valid(func(l *credential.Lease) { l.Revision = 5 }), valid(func(l *credential.Lease) { l.Revision = 3 }),
		}}, nil, "strictly greater"},
		{"lease as its own parent", map[string][]credential.Lease{"api": {valid(func(l *credential.Lease) {
			l.Handle, l.ParentLeases = []byte("same"), [][]byte{[]byte("same")}
		})}}, nil, "the lease itself"},
		{"unknown revocation class", map[string][]credential.Lease{"api": {valid(func(l *credential.Lease) {
			l.Revocation = "not-a-class"
		})}}, nil, "revocation class"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := h.Bind(ctx, tc.slots)
			if err == nil || strings.Contains(err.Error(), providerMarker) ||
				tc.class != nil && !errors.Is(err, tc.class) || !strings.Contains(err.Error(), tc.text) {
				t.Fatalf("the script was admitted, lost its class or disclosed its content: %v", err)
			}
		})
	}
	// The refusals left the profile usable; a valid script still binds and delivers.
	providerOK(t, "bind a valid script", h.Bind(ctx, map[string][]credential.Lease{"api": {token(providerMarker)}}))
	expectToken(ctx, t, startSource(ctx, t, h, "api"), providerMarker, 1)
}

// A handle that a withdrawal denied must not be bound again: it would fail
// every delivery as an unbound credential, far from the script's mistake.
func TestBindRefusesAHandleWithdrawnEarlier(t *testing.T) {
	h := bearerConsumer(t, "api")
	ctx := providerContext(t)
	lease := token(providerMarker)
	lease.Handle = []byte("reused-handle")
	providerOK(t, "first bind", h.Bind(ctx, map[string][]credential.Lease{"api": {lease}}))
	startSource(ctx, t, h, "api")
	providerOK(t, "withdraw", h.Withdraw("api"))
	err := h.Bind(ctx, map[string][]credential.Lease{"api": {lease}})
	if err == nil || !strings.Contains(err.Error(), "withdrawn earlier") ||
		strings.Contains(err.Error(), "reused-handle") {
		t.Fatalf("a withdrawn handle was bound again or named in its refusal: %v", err)
	}
	lease.Handle = []byte("fresh-handle")
	providerOK(t, "bind with a new handle", h.Bind(ctx, map[string][]credential.Lease{"api": {lease}}))
	expectToken(ctx, t, startSource(ctx, t, h, "api"), providerMarker, 1)
}

// Only an undefined class is a script error: each of the SDK's three classes binds and delivers.
func TestBindAcceptsEveryDefinedRevocationClass(t *testing.T) {
	h := bearerConsumer(t, "api")
	ctx := providerContext(t)
	for _, class := range []credential.RevocationClass{credential.TTLBound, credential.Explicit, credential.Verified} {
		lease := token(providerMarker)
		lease.Revocation = class
		providerOK(t, "bind a "+string(class)+" lease", h.Bind(ctx, map[string][]credential.Lease{"api": {lease}}))
		expectToken(ctx, t, startSource(ctx, t, h, "api"), providerMarker, 1)
	}
}
